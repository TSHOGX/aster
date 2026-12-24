"use client";

import Link from "next/link";
import { evolutionSectionPath } from "../../../web/application-paths";
import { intlLocale } from "../../../web/i18n/locale";
import { RunHandoff } from "./run-handoff";
import { useRouter, useSearchParams } from "next/navigation";
import { useCallback, useEffect, useRef, useState } from "react";
import { useRead } from "../lib/use-read";
import { APIError, base, type GroupPage } from "../lib/api";
import { ArtifactPreview } from "./artifact-preview";
import { RunExperiment } from "./run-experiment";
import { RunAttempt, type Attempt } from "./run-attempt";
import { useT } from "../lib/i18n";
import { WorkflowCanvas, type CanvasWorkflow, type NodeState } from "./workflow-canvas";

type Run = { draft_test?: { kind: string; node_id?: string; source: { run_id: string }; draft: { id: string; revision: number } }; id: string; state: string; fence: number; handoff: string; result_branch?: string; evaluation_state: string; experiment_of?: string; retry_of?: string; pins: { output?: { library_id: string; prefix: string }; base?: { commit_id: string }; template?: { id: string; revision: number }; workflow?: { id?: string; revision?: number }; service?: { id?: string; revision?: number }; configuration_revision?: number }; budget: { max_tokens: number; max_cost_micros: number; max_attempts: number; timeout_seconds: number; max_artifact_bytes: number }; created_at: string };
type Event = { id: string; sequence: number; kind: string; attempt_id?: string; timestamp: string; artifacts?: { id: string }[] };
type AttemptPage = { items: Attempt[]; next_after: string; has_more: boolean };
type ArtifactPage = { items: Artifact[]; next_after: string; has_more: boolean };
type Artifact = { id: string; digest: string; size: number; media_type: string; schema_digest: string; policy_revision: number };

type Debugger = { budget: { spent: { tokens: number; cost_micros: number }; held: { tokens: number; cost_micros: number }; available: { tokens: number; cost_micros: number } }; counts: { attempts: number; events: number; provider_observations: number }; next_after: string; has_more: boolean; provider_observations: { call: { id: string; idempotency_key: string; request: { id: string; digest: string; size: number } }; outcome: { state: string; provider_request_id: string; usage: { tokens: number; cost_micros: number }; output?: { id: string }; evidence?: { id: string }[] } }[]; opaque: string[] };

export function RunInspector({ group, run }: { group: string; run: string }) {
  return <Inspector key={`${group}:${run}`} group={group} run={run} />;
}

function Inspector({ group, run }: { group: string; run: string }) {
  const tr = useT(); const router = useRouter(); const [value, setValue] = useState<Run>(); const [comparison, setComparison] = useState<Run>(); const [comparisonDebugger, setComparisonDebugger] = useState<Debugger>(); const [events, setEvents] = useState<Event[]>([]); const [attempts, setAttempts] = useState<Attempt[]>([]); const [artifacts, setArtifacts] = useState<Artifact[]>([]); const [debuggerValue, setDebuggerValue] = useState<Debugger>(); const [error, setError] = useState(""); const [stale, setStale] = useState(false); const [busy, setBusy] = useState(false); const [evidenceReady, setEvidenceReady] = useState(false); const [readComplete, setReadComplete] = useState(false);
  const access = useRead<GroupPage>(`/groups/${encodeURIComponent(group)}`);
  const canRun = access.data?.items[0]?.can_run === true;
  const search = useSearchParams(); const selectedID = search.get("attempt") ?? "";
  // Reads see the latest selection without re-running the full refresh on every click.
  const selection = useRef(selectedID);
  const [selectedAttempt, setSelectedAttempt] = useState<Attempt>(); const [selectionMissing, setSelectionMissing] = useState(false);
  function selectAttempt(id: string) {
    const url = new URL(window.location.href);
    if (id) url.searchParams.set("attempt", id); else url.searchParams.delete("attempt");
    window.history.pushState(null, "", url.pathname + url.search + url.hash);
  }
  const attemptPages = useRef(1); const providerPages = useRef(1);
  const [moreAttempts, setMoreAttempts] = useState(false); const [sourceAttempts, setSourceAttempts] = useState<Attempt[]>([]);
  const [moreProviders, setMoreProviders] = useState(false);
  const artifactPages = useRef(1); const [moreArtifacts, setMoreArtifacts] = useState(false);
  const activeRead = useRef<AbortController | null>(null);
  const retainedEvents = useRef<Event[]>([]); const cursor = useRef(0);
  const root = `${base}/api/v1/groups/${encodeURIComponent(group)}/runs/${encodeURIComponent(run)}`;
  // An explicit refresh reads the event pages again from the beginning, so
  // events that are no longer served are dropped from what is retained.
  const resetEventPages = useCallback(() => {
    retainedEvents.current = []; cursor.current = 0;
  }, []);
  const clearEvidence = useCallback(() => {
    setSelectedAttempt(undefined); setSelectionMissing(false);
    setEvents([]); setAttempts([]); setArtifacts([]); setMoreArtifacts(false); setDebuggerValue(undefined);
    setComparison(undefined); setComparisonDebugger(undefined); setSourceAttempts([]); setMoreAttempts(false); setMoreProviders(false); setEvidenceReady(false); setReadComplete(false);
  }, []);
  const read = useCallback(async (refresh = true, completeShown = false) => {
    // Polls never overlap. Explicit refresh supersedes and aborts an older read.
    if (!refresh && activeRead.current) return;
    activeRead.current?.abort();
    const controller = new AbortController(); activeRead.current = controller;
    const options = { credentials: "same-origin", cache: "no-store", signal: controller.signal } as const;
    if (refresh) resetEventPages();
    let current: Run | undefined;
    try {
      const response = await fetch(root, options);
      if (!response.ok) throw new APIError(response.status);
      const next = await response.json() as Run;
      if (controller.signal.aborted) return;
      current = next;
      const evidence = async (path: string) => {
        const response = await fetch(path, options);
        if (!response.ok) throw new APIError(response.status);
        return response.json();
      };
      const readArtifacts = async () => {
        const items = new Map<string, Artifact>(); let path = `${root}/artifacts`; let more = false;
        for (let index = 0; index < artifactPages.current; index++) {
          const page = await evidence(path) as ArtifactPage;
          for (const item of page.items) items.set(item.id, item);
          more = page.has_more;
          if (!more) break;
          path = `${root}/artifacts?after=${encodeURIComponent(page.next_after)}&limit=100`;
        }
        return { items: [...items.values()], has_more: more };
      };
      const readAttempts = async (runRoot: string) => {
        const items = new Map<string, Attempt>(); let path = `${runRoot}/attempts?limit=100`; let more = false;
        for (let index = 0; index < attemptPages.current; index++) {
          const page = await evidence(path) as AttemptPage;
          for (const item of page.items) items.set(item.call.id, item);
          more = page.has_more;
          if (!more) break;
          path = `${runRoot}/attempts?after=${encodeURIComponent(page.next_after)}&limit=100`;
        }
        return { items: [...items.values()], has_more: more };
      };
      const readDebugger = async () => {
        const observations = new Map<string, Debugger["provider_observations"][number]>();
        let path = `${root}/debugger`; let result: Debugger | undefined;
        for (let index = 0; index < providerPages.current; index++) {
          result = await evidence(path) as Debugger;
          for (const item of result.provider_observations) observations.set(item.call.id, item);
          if (!result.has_more) break;
          path = `${root}/debugger?after=${encodeURIComponent(result.next_after)}&limit=100`;
        }
        return { ...result!, provider_observations: [...observations.values()] };
      };
      const selectedID = selection.current;
      const readSelectedAttempt = async () => {
        if (!selectedID || !/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(selectedID)) return undefined;
        const response = await fetch(`${root}/attempts/${encodeURIComponent(selectedID)}`, options);
        if (response.status === 404) return undefined;
        if (!response.ok) throw new APIError(response.status);
        const record = await response.json() as Attempt;
        if (record.call.id !== selectedID) throw new Error("selected attempt identity mismatch");
        return record;
      };
      const [page, attemptPage, artifactPage, debug, selected] = await Promise.all([
        evidence(`${root}/events?after=${cursor.current}&limit=100`),
        readAttempts(root), readArtifacts(), readDebugger(), readSelectedAttempt(),
      ]) as [{ events: Event[]; next_after: number }, { items: Attempt[]; has_more: boolean }, { items: Artifact[]; has_more: boolean }, Debugger, Attempt | undefined];
      let source: Run | undefined, sourceDebugger: Debugger | undefined;
      let sourcePage: { items: Attempt[]; has_more: boolean } = { items: [], has_more: false };
      let comparisonUnavailable = false;
      if (next.experiment_of) {
        const sourceRoot = `${base}/api/v1/groups/${encodeURIComponent(group)}/runs/${encodeURIComponent(next.experiment_of)}`;
        const [sourceResponse, debuggerResponse] = await Promise.all([fetch(sourceRoot, options), fetch(`${sourceRoot}/debugger`, options)]);
        if (sourceResponse.ok && debuggerResponse.ok) {
          [source, sourceDebugger] = await Promise.all([sourceResponse.json(), debuggerResponse.json()]) as [Run, Debugger];
          sourcePage = await readAttempts(sourceRoot);
        } else comparisonUnavailable = true;
      }
      if (controller.signal.aborted) return;
      setValue(next); setSelectedAttempt(selected); setSelectionMissing(!!selectedID && !selected);
      const merged = new Map(retainedEvents.current.map(event => [event.id, event]));
      for (const event of page.events) merged.set(event.id, event);
      retainedEvents.current = [...merged.values()].sort((a, b) => a.sequence - b.sequence);
      cursor.current = Math.max(cursor.current, page.next_after);
      setEvents(retainedEvents.current); setAttempts(attemptPage.items); setArtifacts(artifactPage.items); setMoreArtifacts(artifactPage.has_more); setDebuggerValue(debug);
      setComparison(source); setComparisonDebugger(sourceDebugger); setSourceAttempts(sourcePage.items); setMoreAttempts(attemptPage.has_more || sourcePage.has_more); setMoreProviders(debug.has_more); setEvidenceReady(true); setReadComplete(true);
      setError(comparisonUnavailable ? "Source comparison is unavailable. Retry or check source access." : ""); setStale(comparisonUnavailable);
    } catch (failure) {
      if (controller.signal.aborted) return;
      controller.abort(); // Stop sibling reads as soon as any evidence read fails.
      const status = failure instanceof APIError ? failure.status : 0;
      // Evidence already shown is dropped only when the server says it is
      // gone or may no longer be read. For any other failure it stays on
      // screen, marked stale, until a later read replaces it.
      const gone = status === 410, forbidden = status === 403;
      if (gone || forbidden) { resetEventPages(); clearEvidence(); }
      // The run shown is the one this read fetched, or else the one shown
      // before. Only a run that was refused drops it, together with its evidence.
      if (forbidden && !current) setValue(undefined); else if (current) setValue(current);
      // Each message names what is missing. When the server refuses the
      // evidence, the run was read and its evidence was not; when it refuses
      // the run, neither was. Any other failure that leaves on the screen what
      // an earlier read brought says that it could not be refreshed.
      const detail = "Run detail is unavailable. Retry or check group access.";
      setError(gone ? "Run evidence has expired. Retained run metadata is still available."
        : forbidden ? (current ? "Run evidence is unavailable. Retry or check source access." : detail)
        : completeShown ? "Run evidence could not be refreshed. Showing the last successful read." : detail);
      setStale(!gone && !forbidden);
    } finally { if (activeRead.current === controller) activeRead.current = null; }
  }, [root, group, clearEvidence, resetEventPages]);
  // A run is settled once its state is final and its handoff is no longer
  // waiting. `readComplete` says that what is on screen came from a read that
  // got every page it asked for.
  const settled = !!value && ["completed", "failed", "cancelled"].includes(value.state) && !["pending", "queued", "not_ready"].includes(value.handoff);
  // A settled run is read again only while a read has not yet got every
  // page it asked for, and then less often.
  const pollEvery = useRef(3000);
  useEffect(() => { pollEvery.current = settled ? 10000 : 3000; }, [settled]);
  // The timer and the buttons that ask for a read run outside a render, so
  // they read the state of the run through this ref, which this effect keeps
  // current.
  const shown = useRef({ settled: false, complete: false });
  useEffect(() => { shown.current = { settled, complete: readComplete }; }, [settled, readComplete]);
  useEffect(() => {
    // The effect synchronizes external projections with this keyed run view.
    // eslint-disable-next-line react-hooks/set-state-in-effect
    void read(true, false);
    // A run that is not settled is read every few seconds, and a hidden tab
    // is not read at all. Once a read shows the run settled and has itself
    // got everything, polling stops: the run will not change on its own, and
    // Refresh reads it again.
    let timer = 0;
    const schedule = () => {
      timer = window.setTimeout(() => {
        if (shown.current.settled && shown.current.complete) return;
        if (!document.hidden) void read(false, shown.current.complete);
        schedule();
      }, pollEvery.current);
    };
    schedule();
    return () => { window.clearTimeout(timer); activeRead.current?.abort(); };
  }, [read]);
  // A new attempt selection only needs the next incremental read.
  useEffect(() => {
    if (selection.current === selectedID) return;
    selection.current = selectedID;
    // Supersede an in-flight poll so the new selection is read now, without clearing evidence.
    activeRead.current?.abort(); activeRead.current = null;
    void read(false, shown.current.complete);
  }, [selectedID, read]);
  async function control(action: string) { if (!value || !canRun || busy) return; setBusy(true); try { const response = await fetch(`${root}/control`, { method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json", Origin: location.origin, "X-CSRF-Token": (await (await fetch(`${base}/api/v1/session`, { credentials: "same-origin" })).json() as { csrf: string }).csrf }, body: JSON.stringify({ request_id: crypto.randomUUID(), run_id: run, expected_fence: value.fence, action }) }); if (!response.ok) throw new Error(); await read(true, shown.current.complete); } catch { setError("Run control is unavailable or the run changed. Reload before retrying."); } finally { setBusy(false); } }
  async function retryRun() { if (!value || !canRun || busy || !["completed", "failed", "cancelled"].includes(value.state)) return; setBusy(true); setError(""); try {
    // Keep this operation stable after a lost reply, including a page reload.
    const sessionResponse = await fetch(`${base}/api/v1/session`, { credentials: "same-origin", cache: "no-store" });
    if (!sessionResponse.ok) throw new Error();
    const session = await sessionResponse.json() as { subject: string; csrf: string };
    const storageKey = `evaluation-retry:${session.subject}:${group}:${run}`;
    let retryRequest: { request_id: string; source_run_id: string; new_run_id: string } | undefined;
    const saved = sessionStorage.getItem(storageKey);
    if (saved) {
      try {
        const parsed = JSON.parse(saved) as typeof retryRequest;
        if (parsed?.source_run_id === run && typeof parsed.request_id === "string" && typeof parsed.new_run_id === "string") retryRequest = parsed;
      } catch { sessionStorage.removeItem(storageKey); }
    }
    retryRequest ??= { request_id: crypto.randomUUID(), source_run_id: run, new_run_id: crypto.randomUUID() };
    sessionStorage.setItem(storageKey, JSON.stringify(retryRequest));
    const response = await fetch(`${root}/retry`, { method: "POST", credentials: "same-origin", headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf }, body: JSON.stringify(retryRequest) }); if (!response.ok) throw new Error(); const created = await response.json() as { id: string }; sessionStorage.removeItem(storageKey); router.push(`/groups/${encodeURIComponent(group)}/runs/${encodeURIComponent(created.id)}`); } catch { setError("Run retry is unavailable. Retry to recover the same request, or check run permissions."); } finally { setBusy(false); } }
  const visibleAttempts = attempts.filter(item => item.call.id !== selectedID);
  if (selectedAttempt && selectedAttempt.call.id === selectedID) visibleAttempts.push(selectedAttempt);
  visibleAttempts.sort((a, b) => a.call.id.localeCompare(b.call.id));
  const semanticRows = (() => {
    if (!comparisonDebugger || !debuggerValue || moreAttempts) return [] as { instance: string; source?: Attempt; experiment?: Attempt; status: string }[];
    const latest = (items: Attempt[]) => new Map([...items].sort((a, b) => (a.call.number ?? 0) - (b.call.number ?? 0)).map(attempt => [attempt.call.instance, attempt]));
    const source = latest(sourceAttempts);
    const current = latest(attempts);
    const instances = [...new Set([...source.keys(), ...current.keys()])].sort();
    return instances.map(instance => {
      const before = source.get(instance); const after = current.get(instance);
      const same = before && after && before.state === after.state && JSON.stringify(before.outputs ?? {}) === JSON.stringify(after.outputs ?? {}) && JSON.stringify(before.inactive ?? []) === JSON.stringify(after.inactive ?? []);
      return { instance, source: before, experiment: after, status: same ? "unchanged" : before && after ? "changed" : after ? "added" : "removed" };
    });
  })();
  if (!value && error) return <div className="session-gate"><h1>{tr("Run inspector")}</h1><p role="alert">{tr(error)}</p><button onClick={() => void read()}>{tr("Retry")}</button><Link prefetch={false} href={evolutionSectionPath(group, "runs", search)}>{tr("Back to runs")}</Link></div>;
  return <div className="editor-page"><header className="section-heading"><div><Link prefetch={false} href={evolutionSectionPath(group, "runs", search)}>{tr("Back to runs")}</Link><h1>{tr("Run inspector")}: {run}</h1><p>{tr("The workflow, provider and input references are frozen for this run.")}</p></div><button onClick={() => void read(true, shown.current.complete)}>{tr("Refresh")}</button></header>{settled && readComplete && !stale && <p role="status">{tr("This run has finished. Refresh to read it again.")}</p>}{stale && <p role="status">{tr("What is shown may be out of date. It is refreshed automatically, or use Refresh.")}</p>}{error && <p role="alert">{tr(error)}</p>}
    {value && <><RunHandoff run={value} /><section className="card run-summary"><h2>{tr("Run status")}: {tr(value.state === "pause_requested" ? "Pausing" : value.state)}</h2><dl><div><dt>{tr("Workflow revision")}</dt><dd>{value.pins.workflow?.id ?? "—"} @{value.pins.workflow?.revision ?? "—"}</dd></div><div><dt>{tr("Service revision")}</dt><dd>{value.pins.service?.id ?? "—"} @{value.pins.service?.revision ?? "—"}</dd></div><div><dt>{tr("Configuration revision")}</dt><dd>{value.pins.configuration_revision ?? "—"}</dd></div><div><dt>{tr("Handoff")}</dt><dd>{tr(value.handoff)}</dd></div><div><dt>{tr("Evaluation")}</dt><dd>{tr(value.evaluation_state)}</dd></div>{value.draft_test && <><div><dt>{tr("Draft test")}</dt><dd>{tr(value.draft_test.kind)} {value.draft_test.node_id ?? ""}</dd></div><div><dt>{tr("Source run")}</dt><dd><Link prefetch={false} href={`/groups/${encodeURIComponent(group)}/runs/${encodeURIComponent(value.draft_test.source.run_id)}`}>{value.draft_test.source.run_id}</Link></dd></div></>}{value.retry_of && <div><dt>{tr("Retry source")}</dt><dd><Link prefetch={false} href={`/groups/${encodeURIComponent(group)}/runs/${encodeURIComponent(value.retry_of)}`}>{value.retry_of}</Link></dd></div>}</dl>{value.state === "pause_requested" && <p role="status">{tr("Pause requested. Current work is finishing before the run pauses.")}</p>}{!access.loading && !canRun && <p role="status">{tr("Run controls require permission to operate runs.")}</p>}<div className="editor-actions"><button disabled={busy || !canRun || !["queued", "running"].includes(value.state)} onClick={() => void control("pause")}>{tr("Pause")}</button><button disabled={busy || !canRun || value.state !== "paused"} onClick={() => void control("resume")}>{tr("Resume")}</button><button disabled={busy || !canRun || !["queued", "running", "pause_requested", "paused"].includes(value.state)} onClick={() => void control("cancel")}>{tr("Cancel")}</button><button disabled={busy || !canRun || !["completed", "failed", "cancelled"].includes(value.state)} onClick={() => void retryRun()}>{tr("Retry as new run")}</button></div>{!value.draft_test && evidenceReady && value.pins.workflow?.id && value.budget && <RunExperiment group={group} run={run} budget={value.budget} enabled={canRun && !busy && value.state === "paused"} /> }</section>{comparison && <section className="card"><h2>{tr("Experiment comparison")}</h2><p>{tr("This experiment keeps the source run immutable.")}</p><dl><div><dt>{tr("Source run")}</dt><dd><Link prefetch={false} href={`/groups/${encodeURIComponent(group)}/runs/${encodeURIComponent(comparison.id)}`}>{comparison.id}</Link></dd></div><div><dt>{tr("Source state")}</dt><dd>{tr(comparison.state)}</dd></div><div><dt>{tr("Experiment workflow")}</dt><dd>{value.pins.workflow?.id ?? "—"} @{value.pins.workflow?.revision ?? "—"}</dd></div><div><dt>{tr("Source workflow")}</dt><dd>{comparison.pins.workflow?.id ?? "—"} @{comparison.pins.workflow?.revision ?? "—"}</dd></div><div><dt>{tr("Source evaluation")}</dt><dd>{tr(comparison.evaluation_state)}</dd></div><div><dt>{tr("Experiment evaluation")}</dt><dd>{tr(value.evaluation_state)}</dd></div><div><dt>{tr("Source attempts")}</dt><dd>{comparisonDebugger?.counts.attempts ?? "—"}</dd></div><div><dt>{tr("Experiment attempts")}</dt><dd>{debuggerValue?.counts.attempts ?? "—"}</dd></div><div><dt>{tr("Source events")}</dt><dd>{comparisonDebugger?.counts.events ?? "—"}</dd></div><div><dt>{tr("Experiment events")}</dt><dd>{debuggerValue?.counts.events ?? "—"}</dd></div></dl>{moreAttempts && <p role="status">{tr("Load all attempt pages to compare execution paths.")}</p>}{semanticRows.length > 0 && <><h3>{tr("Semantic attempt comparison")}</h3><table><thead><tr><th>{tr("Execution path")}</th><th>{tr("Source")}</th><th>{tr("Experiment")}</th><th>{tr("Difference")}</th></tr></thead><tbody>{semanticRows.map(row => <tr key={row.instance}><th scope="row"><code>{row.instance}</code></th><td>{row.source ? `${tr(row.source.state)} · ${row.source.call.node.kind ?? "unknown"}` : "—"}</td><td>{row.experiment ? `${tr(row.experiment.state)} · ${row.experiment.call.node.kind ?? "unknown"}` : "—"}</td><td>{tr(row.status)}</td></tr>)}</tbody></table></>}</section>}{debuggerValue && <section className="card"><h2>{tr("Execution debugger")}</h2><dl><div><dt>{tr("Tokens spent")}</dt><dd>{debuggerValue.budget.spent.tokens}</dd></div><div><dt>{tr("Cost")}</dt><dd>{debuggerValue.budget.spent.cost_micros}</dd></div><div><dt>{tr("Held budget")}</dt><dd>{debuggerValue.budget.held.tokens} / {debuggerValue.budget.held.cost_micros}</dd></div><div><dt>{tr("Durable attempts")}</dt><dd>{debuggerValue.counts.attempts}</dd></div><div><dt>{tr("Events")}</dt><dd>{debuggerValue.counts.events}</dd></div></dl>{debuggerValue.opaque.map(item => <p role="status" key={item}>{tr("Opaque provider evidence")}: {item}</p>)}{moreProviders && <><p role="status">{tr("More provider observations are available.")}</p><button onClick={() => { providerPages.current++; void read(false, shown.current.complete); }}>{tr("Load more provider observations")}</button></>}{debuggerValue.provider_observations.length ? <ul>{debuggerValue.provider_observations.map(observation => <li key={observation.call.id}><code>{observation.call.id}</code> · {tr(observation.outcome.state)} · {observation.outcome.usage.tokens} {tr("tokens")} · {observation.outcome.usage.cost_micros} {tr("cost units")}{observation.outcome.evidence?.length ? <small> · {tr("Provider evidence")}: {observation.outcome.evidence.map(item => <ArtifactPreview key={item.id} root={root} id={item.id} label={item.id} />)}</small> : null}</li>)}</ul> : <p>{tr("No provider observations are visible yet.")}</p>}</section>}{evidenceReady && value.pins.workflow?.id && <ExecutedGraph root={root} attempts={attempts} selectedID={selectedID} onSelect={selectAttempt} />}<div className="workbench-grid run-grid"><section className="card"><h2>{tr("Node attempts")}</h2>{moreAttempts && <><p role="status">{tr("More attempts are available.")}</p><button onClick={() => { attemptPages.current++; void read(false, shown.current.complete); }}>{tr("Load more attempts")}</button></>}{selectionMissing && <p role="status">{tr("Selected attempt is missing or was not retained.")}</p>}{!visibleAttempts.length && <p>{tr("No node attempts are visible yet.")}</p>}<ol>{visibleAttempts.map(attempt => <li key={attempt.call.id}><RunAttempt attempt={attempt} group={group} run={run} selected={selectedID === attempt.call.id} onSelect={selectAttempt} /></li>)}</ol></section><section className="card"><h2>{tr("Event timeline")}</h2>{!events.length && <p>{tr("Waiting for execution events…")}</p>}<ol>{events.map(event => <li key={event.id}><time dateTime={event.timestamp}>{new Date(event.timestamp).toLocaleTimeString(intlLocale())}</time> · {tr(event.kind)} {event.attempt_id && <button onClick={() => selectAttempt(event.attempt_id!)}>{event.attempt_id}</button>}{event.artifacts?.length ? <small> · {tr("Artifacts")}: {event.artifacts.map(artifact => artifact.id).join(", ")}</small> : null}</li>)}</ol><h3>{tr("Artifact metadata")}</h3>{moreArtifacts && <><p role="status">{tr("More artifact metadata is available.")}</p><button onClick={() => { artifactPages.current++; void read(false, shown.current.complete); }}>{tr("Load more artifacts")}</button></>}{artifacts.length ? <ul>{artifacts.map(artifact => <li key={artifact.id}><code>{artifact.id}</code> · {artifact.size} bytes · {artifact.media_type}<small> · {artifact.digest}</small> <ArtifactPreview root={root} id={artifact.id} /></li>)}</ul> : <p>{tr("No artifacts are visible yet.")}</p>}</section></div></>}
  </div>;
}

// The frozen revision is overlaid with the latest durable attempt per node.
// Nodes without an attempt stay unmarked: absence is not shown as success.
function ExecutedGraph({ root, attempts, selectedID, onSelect }: { root: string; attempts: Attempt[]; selectedID: string; onSelect: (id: string) => void }) {
  const tr = useT(); const [graph, setGraph] = useState<CanvasWorkflow>(); const [error, setError] = useState(false);
  useEffect(() => {
    const abort = new AbortController();
    void fetch(`${root}/workflow`, { credentials: "same-origin", cache: "no-store", signal: abort.signal }).then(async response => {
      if (!response.ok) throw new Error();
      const value = await response.json() as { workflow?: CanvasWorkflow };
      if (!value.workflow || !Array.isArray(value.workflow.nodes)) throw new Error();
      if (!abort.signal.aborted) setGraph(value.workflow);
    }).catch(() => { if (!abort.signal.aborted) setError(true); });
    return () => abort.abort();
  }, [root]);
  const latest = new Map<string, Attempt>();
  for (const attempt of attempts) { const node = attempt.call.node.id; if (node) latest.set(node, attempt); }
  const states: Record<string, NodeState> = Object.fromEntries([...latest].map(([node, attempt]) => [node, { state: attempt.state }]));
  const selectedNode = attempts.find(attempt => attempt.call.id === selectedID)?.call.node.id ?? "";
  return <section className="card" aria-labelledby="executed-graph"><h2 id="executed-graph">{tr("Executed graph")}</h2>
    {error && <p role="alert">{tr("The frozen workflow graph is unavailable. Attempts below remain the authoritative record.")}</p>}
    {!graph && !error && <p role="status">{tr("Loading workflow…")}</p>}
    {graph && <><WorkflowCanvas workflow={graph} layout={{}} readOnly states={states} selected={selectedNode} onSelect={id => { const attempt = latest.get(id); if (attempt) onSelect(attempt.call.id); }} />
      <p className="hint">{tr("Select a node to open its latest attempt. Unmarked nodes have no visible attempt yet.")}</p></>}
  </section>;
}

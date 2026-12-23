"use client";
import { useEffect, useRef, useState } from "react";
import { api, APIError, base, bytes, requestID, type Entry, type Version } from "../lib/api";
import { branchAPI, conflictAPI, type Branch, type BranchChange, type PreparedIntegration } from "../lib/branches";
import { integrationEndpoint, readIntegrationCommand, type IntegrationAction, type IntegrationCommand } from "../lib/integration-recovery";
import { currentReviews, type ReviewDecision } from "../lib/reviews";
import { useT } from "../lib/i18n";
import { ConflictEditor } from "./conflict-workspace";
import { useStudio } from "./studio-provider";

type Evaluation = {id:string;group_id?:string;requirement_digest:string;state:string;outcome:string};
type View = { evaluations: Evaluation[]; evaluation: string; digest: string; identity: NonNullable<PreparedIntegration["identity"]>; readiness: string; acceptance: string; accepted_commit?: string; reviews: ReviewDecision[] };
type Change = { path: string; change: string };
type FilePreview = { commit_id: string; entry: Entry; text?: string; preview: string };
type CompositionOption = { branch: Branch; changes: BranchChange[]; next: string; total?: number };
const compositionKey = (branch: Branch) => `${branch.id}:${branch.head}`;
const verdictLabel: Record<string, string> = { approve: "Approved", changes_requested: "Changes requested", reject: "Rejected" };

export function IntegrationReview({ branch }: { branch: Branch }) {
  const tr = useT();
  const studio = useStudio();
  const [workspace, setWorkspace] = useState("");
  const [conflictBlocked, setConflictBlocked] = useState(false);
  const [replacementWorkspace, setReplacementWorkspace] = useState("");
  const [view, setView] = useState<View>();
  const [changes, setChanges] = useState<Change[]>([]);
  const [next, setNext] = useState("");
  const [conflicts, setConflicts] = useState<PreparedIntegration["conflicts"]>([]);
  const [file, setFile] = useState<{ path: string; main?: FilePreview; result?: FilePreview }>();
  const [rationale, setRationale] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [label, setLabel] = useState("");
  const [note, setNote] = useState("");
  const [tokens,setTokens]=useState("10000"),[cost,setCost]=useState("1000000"),[timeout,setTimeoutSeconds]=useState("60");
  const [release, setRelease] = useState<Version>();
  // Set when a read of the publishing release failed and the release last read
  // is still shown. The poll goes on; a read that succeeds clears it.
  const [stale, setStale] = useState(false);
  const [composition, setComposition] = useState<CompositionOption[]>([]);
  const [compositionNext, setCompositionNext] = useState("");
  const [compositionLoading, setCompositionLoading] = useState(true);
  const [selectedComposition, setSelectedComposition] = useState<Record<string, string[]>>({});
  const compositionResult = view?.identity.selections ?? [];
  const root = `/libraries/${encodeURIComponent(branch.library_id)}`;
  const readRequest = useRef<AbortController>(undefined), running = useRef(false), mounted = useRef(true);
  const [reloadRevision, setReloadRevision] = useState(0);
  // The composition catalog was built for this head and reload; a background
  // refresh that reports the same head must not discard loaded pages or picks.
  const compositionBuilt = useRef({ key: "", head: "", reload: -1 });
  const evidenceRevision = useRef(0);
  const operationLabels: Record<IntegrationAction, string> = { prepare: "Prepare integration", compose: "Prepare selected composition", review: "Review rationale", merge: "Merge approved integration", evaluation: "Request evaluation", publish: "Publish accepted commit" };
  const unavailable = "Integration evidence is unavailable. Reload or check Volume access.";
  const hideEvidence = (preserveWorkspace = false) => {
    evidenceRevision.current++; setRecoveryReady(false); setStale(false);
    setView(undefined); setChanges([]); setNext(""); setFile(undefined); setComposition([]); setCompositionNext(""); setRelease(undefined); if (!preserveWorkspace) { setConflicts([]); setWorkspace(""); }
  };
  const beginRead = () => { readRequest.current?.abort(); const abort = new AbortController(); readRequest.current = abort; return abort; };
  const retained = useRef<IntegrationCommand>(undefined), hydrated = useRef(false);
  const [pending, setPending] = useState<IntegrationCommand>();
  const [recoveryReady, setRecoveryReady] = useState(false), [invalidRecovery, setInvalidRecovery] = useState(false);
  const [storageError, setStorageError] = useState("");
  const recoveryKey = `studio-integration:${JSON.stringify([studio.session?.issuer, studio.session?.subject, branch.library_id, branch.id])}`;
  const storageMessage = "Local operation recovery is unavailable. Keep this tab open until the operation is confirmed.";
  function remember(command?: IntegrationCommand) {
    retained.current = command; setPending(command);
    try { if (command) sessionStorage.setItem(recoveryKey, JSON.stringify(command)); else sessionStorage.removeItem(recoveryKey); setStorageError(""); }
    catch { setStorageError(storageMessage); }
  }
  useEffect(() => {
    const abort = new AbortController(), revision = evidenceRevision.current;
    setRecoveryReady(false);
    void branchAPI.read(branch.library_id, branch.id, abort.signal).then(() => {
      if (abort.signal.aborted || revision !== evidenceRevision.current) return;
      if (!hydrated.current) {
        try {
          const raw = sessionStorage.getItem(recoveryKey);
          if (raw) { try { retained.current = readIntegrationCommand(raw, branch.library_id, branch.id); } catch { setInvalidRecovery(true); } }
        } catch { setStorageError(storageMessage); }
        hydrated.current = true;
      }
      setPending(retained.current); setRecoveryReady(true);
    }).catch(() => { if (!abort.signal.aborted) { hideEvidence(); setError(unavailable); } });
    return () => abort.abort();
  }, [recoveryKey, branch.library_id, branch.id, reloadRevision]);
  useEffect(() => {
    if (!pending || !storageError) return;
    const warn = (event: BeforeUnloadEvent) => { event.preventDefault(); event.returnValue = ""; };
    window.addEventListener("beforeunload", warn); return () => window.removeEventListener("beforeunload", warn);
  }, [pending, storageError]);
  const mutationBlocked = busy || !recoveryReady || !!pending || invalidRecovery;
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; readRequest.current?.abort(); };
  }, []);
  useEffect(() => {
    const revision = evidenceRevision.current;
    const params = new URL(location.href).searchParams;
    const conflict = params.get("conflict");
    if (conflict) {
      const abort = beginRead();
      // eslint-disable-next-line react-hooks/set-state-in-effect -- Restore only currently authorized URL-pinned evidence.
      setBusy(true);
      void conflictAPI.read(branch.library_id,conflict,abort.signal).then(value=>{if(!abort.signal.aborted&&revision===evidenceRevision.current){setWorkspace(value.id);setConflicts(value.conflicts);}}).catch(()=>{if(!abort.signal.aborted){hideEvidence();setError(unavailable);}}).finally(()=>{if(!abort.signal.aborted)setBusy(false);});
      return ()=>abort.abort();
    }
    const digest = params.get("integration");
    const publication = params.get("publication");
    if (!digest) return;
    const abort = beginRead();
    setBusy(true);setError("");setView(undefined);setChanges([]);setFile(undefined);
    void Promise.all([
      api<View>(`${root}/integrations/${encodeURIComponent(digest)}`, { signal: abort.signal }),
      api<{ changes: Change[]; next: string }>(`${root}/integrations/${encodeURIComponent(digest)}/changes`, { signal: abort.signal }),
      publication ? api<Version>(`${root}/versions/${encodeURIComponent(publication)}`, { signal: abort.signal }) : undefined,
    ]).then(([current, page, version]) => { if (!abort.signal.aborted && revision === evidenceRevision.current) { setView(current); setChanges(page.changes); setNext(page.next); setRelease(version?.accepted_commit === current.accepted_commit ? version : undefined); } }).catch(() => { if (!abort.signal.aborted) { hideEvidence(); setError(unavailable); } }).finally(() => { if (!abort.signal.aborted) setBusy(false); });
    return () => abort.abort();
  }, [root, branch.library_id, reloadRevision]);
  useEffect(() => {
    const built = compositionBuilt.current, key = `${branch.library_id}:${branch.id}`;
    if (built.key === key && built.head === branch.head && built.reload === reloadRevision) return;
    const abort = new AbortController(), revision = evidenceRevision.current;
    // Replace the scoped composition catalog when its selected immutable head changes.
    setCompositionLoading(true); setComposition([]); setCompositionNext("");
    void (async () => {
      const page = await branchAPI.list(branch.library_id, "", abort.signal);
      const selected = page.branches.find(item => item.id === branch.id) ?? await branchAPI.read(branch.library_id, branch.id, abort.signal);
      const all = page.branches.some(item => item.id === selected.id) ? page.branches : [selected, ...page.branches];
      const selectedPage = selected.head !== selected.initial_base ? await branchAPI.headDiff(selected, "", abort.signal) : undefined;
      if (abort.signal.aborted || revision !== evidenceRevision.current) return;
      const options: CompositionOption[] = all.filter(item => item.head && item.head !== item.initial_base).map(item => item.id === selected.id && selectedPage
        ? { branch: item, changes: selectedPage.changes, next: selectedPage.next, total: selectedPage.total }
        : { branch: item, changes: [], next: "" });
      compositionBuilt.current = { key, head: selected.head, reload: reloadRevision };
      setComposition(options); setCompositionNext(page.next);
      setSelectedComposition(previous => Object.fromEntries(options.map(option => [compositionKey(option.branch), previous[compositionKey(option.branch)] ?? (option.branch.id === branch.id ? option.changes.map(change => change.path) : [])])));
    })().catch(() => { if (!abort.signal.aborted) { hideEvidence(true); setError(unavailable); } }).finally(() => { if (!abort.signal.aborted) setCompositionLoading(false); });
    return () => abort.abort();
  }, [branch.library_id, branch.id, branch.head, reloadRevision]);
  useEffect(() => {
    if (!release || !["pending", "validating"].includes(release.state)) return;
    const abort = new AbortController();
    let timer = 0;
    // A poll that fails keeps what is on the screen and is tried again on the
    // next tick. The evidence is dropped only when the server says the release
    // is gone or may no longer be read.
    // One read is in flight at a time: a tick or the return to the tab waits
    // for it, so that no later state is replaced by an earlier one.
    let busy = false;
    const poll = () => {
      if (busy) return;
      busy = true;
      void api<Version>(`${root}/versions/${encodeURIComponent(release.id)}`, { signal: abort.signal })
        .then(value => { if (!abort.signal.aborted) { setRelease(value); setStale(false); } })
        .catch((cause: unknown) => {
          if (abort.signal.aborted) return;
          if (cause instanceof APIError && [401, 403, 404, 410].includes(cause.status)) { hideEvidence(); setError(unavailable); }
          else setStale(true);
        })
        .finally(() => { busy = false; });
    };
    // A hidden tab is not polled; it is read when the tab is shown again.
    const schedule = () => { timer = window.setTimeout(() => { timer = 0; if (!document.hidden) poll(); schedule(); }, 2000); };
    schedule();
    const shown = () => { if (!document.hidden) poll(); };
    document.addEventListener("visibilitychange", shown);
    return () => { clearTimeout(timer); abort.abort(); document.removeEventListener("visibilitychange", shown); };
  }, [release, root]);
  const publish = async () => {
    if (!view?.accepted_commit) return;
    await start("publish", view.digest, { accepted_commit: view.accepted_commit, label, note });
  };
  const run = async (action: () => Promise<void>) => {
    if (running.current) return;
    running.current = true; readRequest.current?.abort(); setBusy(true); setError("");
    try { await action(); } catch (e) {
      if (mounted.current) {
        if (e instanceof APIError && [401,403,404].includes(e.status)) hideEvidence();
        setError(retained.current ? "Integration operation is unconfirmed. Recover the original request before starting another action." : e instanceof APIError ? String(e) : unavailable);
      }
    } finally { running.current = false; if (mounted.current) setBusy(false); }
  };
  const load = async (digest: string) => {
    if (!mounted.current) return;
    const url = new URL(location.href);
    if (url.searchParams.get("integration") !== digest) { url.searchParams.delete("publication"); setRelease(undefined); }
    url.searchParams.set("integration", digest); url.searchParams.delete("conflict"); history.replaceState(null, "", url);
    const abort = beginRead(), revision = evidenceRevision.current;
    setView(undefined); setChanges([]); setNext(""); setFile(undefined);
    try {
      const [current, page] = await Promise.all([
        api<View>(`${root}/integrations/${encodeURIComponent(digest)}`, { signal: abort.signal }),
        api<{ changes: Change[]; next: string }>(`${root}/integrations/${encodeURIComponent(digest)}/changes`, { signal: abort.signal }),
      ]);
      if (!abort.signal.aborted && revision === evidenceRevision.current) { setView(current); setChanges(page.changes); setNext(page.next); }
    } catch (cause) { if (!abort.signal.aborted) hideEvidence(); throw cause; }
  };
  async function execute(command: IntegrationCommand) {
    if (!studio.session || !recoveryReady) return;
    remember(command);
    let result: unknown;
    try { result = await api(`${root}${integrationEndpoint(command)}`, { method: "POST", body: command.body }, studio.session.csrf); }
    catch (cause) {
      if (cause instanceof APIError && cause.status < 500 && ![401, 403].includes(cause.status)) remember();
      throw cause;
    }
    if (!mounted.current) return;
    const url = new URL(location.href);
    if (command.action === "publish") {
      const version = result as Version;
      url.searchParams.set("integration", command.digest); url.searchParams.set("publication", version.id);
      history.replaceState(null, "", url); remember();
      await load(command.digest);
      if (mounted.current) { setRelease(version); studio.changed(); }
      return;
    }
    if (command.action === "prepare" || command.action === "compose") {
      const prepared = result as PreparedIntegration;
      setReplacementWorkspace("");
      setConflicts(prepared.conflicts ?? []); setWorkspace(prepared.conflict_workspace_id ?? "");
      url.searchParams.delete("publication");
      if (prepared.conflict_workspace_id) { url.searchParams.set("conflict", prepared.conflict_workspace_id); url.searchParams.delete("integration"); }
      else { url.searchParams.set("integration", prepared.digest); url.searchParams.delete("conflict"); }
      history.replaceState(null, "", url); remember();
      if (prepared.identity) await load(prepared.digest);
      else { setView(undefined); setChanges([]); setNext(""); setFile(undefined); setRelease(undefined); }
      return;
    }
    url.searchParams.set("integration", command.digest); url.searchParams.delete("conflict");
    history.replaceState(null, "", url); remember();
    await load(command.digest);
    if (command.action === "merge") studio.changed();
  }
  async function start(action: IntegrationAction, digest: string, body: object) {
    if (retained.current || invalidRecovery || !recoveryReady) return;
    const command = { library: branch.library_id, branch: branch.id, action, digest, body: JSON.stringify({ request_id: requestID(), ...body }) };
    let checked: IntegrationCommand;
    try { checked = readIntegrationCommand(JSON.stringify(command), branch.library_id, branch.id); }
    catch { throw new APIError(400, "invalid_request", tr("Check integration request fields before continuing.")); }
    await execute(checked);
  }
  async function discardRecovery() {
    if (await studio.ask("Discard integration recovery", "The operation may already have succeeded. Discard its local request identity?", ["Keep recovery", "Discard"]) !== "Discard") return;
    try { sessionStorage.removeItem(recoveryKey); } catch { setStorageError(storageMessage); return; }
    retained.current = undefined; setPending(undefined); setInvalidRecovery(false); setStorageError("");
    hideEvidence(); setReloadRevision(value => value + 1);
  }
  const prepare = async (rebindDigest = "") => {
    const [current, main, policy] = await Promise.all([branchAPI.read(branch.library_id, branch.id), branchAPI.main(branch.library_id), api<{ revision: number }>(`${root}/merge-policy`)]);
    if (!mounted.current) return;
    await start("prepare", rebindDigest, { branch_id: current.id, expected_head: current.head, expected_main: main.commit_id, expected_policy_revision: policy.revision, ...(rebindDigest ? { rebind_prepared_digest: rebindDigest } : {}) });
  };
  async function loadCompositionPaths(option: CompositionOption) {
    const abort = beginRead(), revision = evidenceRevision.current;
    try {
      const page = await branchAPI.headDiff(option.branch, option.next, abort.signal);
      if (abort.signal.aborted || revision !== evidenceRevision.current) return;
      setComposition(items => items.map(item => compositionKey(item.branch) === compositionKey(option.branch)
        ? { ...item, changes: [...item.changes, ...page.changes], total: page.total, next: page.next } : item));
    } catch (cause) { if (!abort.signal.aborted) hideEvidence(true); throw cause; }
  }
  async function loadCompositionBranches() {
    const abort = beginRead(), revision = evidenceRevision.current;
    try {
      const page = await branchAPI.list(branch.library_id, compositionNext, abort.signal);
      if (abort.signal.aborted || revision !== evidenceRevision.current) return;
      setComposition(items => [...items, ...page.branches.filter(item => item.head && item.head !== item.initial_base && !items.some(old => old.branch.id === item.id)).map(item => ({ branch: item, changes: [], next: "" }))]);
      setCompositionNext(page.next);
    } catch (cause) { if (!abort.signal.aborted) hideEvidence(true); throw cause; }
  }
  const compose = async () => {
    const sources = composition.filter(option => (selectedComposition[compositionKey(option.branch)] ?? []).length > 0).map(option => ({ branch_id: option.branch.id, expected_head: option.branch.head, selected_paths: selectedComposition[compositionKey(option.branch)] ?? [] }));
    if (!sources.length) return;
    const [main, policy] = await Promise.all([branchAPI.main(branch.library_id), api<{ revision: number }>(`${root}/merge-policy`)]);
    if (!mounted.current) return;
    setView(undefined); setChanges([]); setNext(""); setFile(undefined); setRelease(undefined);
    await start("compose", "", { expected_main: main.commit_id, expected_policy_revision: policy.revision, branches: sources });
  };
  const inspect = async (change: Change) => {
    if (!view) return;
    const abort = beginRead(), revision = evidenceRevision.current; setFile(undefined);
    const read = (side: string) => api<FilePreview>(`${root}/integrations/${encodeURIComponent(view.digest)}/file?${new URLSearchParams({ side, path: change.path })}`, { signal: abort.signal });
    try {
      const [main, result] = await Promise.all([change.change === "added" ? undefined : read("main"), change.change === "removed" ? undefined : read("result")]);
      if (!abort.signal.aborted && revision === evidenceRevision.current) setFile({ path: change.path, main, result });
    } catch (cause) { if (!abort.signal.aborted) hideEvidence(); throw cause; }
  };
  const review = async (verdict: "approve" | "changes_requested" | "reject") => {
    if (view) await start("review", view.digest, { prepared_digest: view.digest, verdict, rationale });
  };
  const merge = async () => {
    if (!view) return;
    // Merging changes main for everyone; confirm with the exact target.
    if (await studio.ask("Merge into main", "Merge this approved integration into main? Main moves to the prepared result; publishing a version is a separate step.", ["Cancel", "Merge"]) !== "Merge") return;
    await start("merge", view.digest, { prepared_digest: view.digest, expected_main: view.identity.main.commit_id });
  };
  const requestEvaluation = async (requirement: string) => {
    if (!view) return;
    const budget = { max_tokens: Number(tokens), max_cost_micros: Number(cost), max_attempts: 1, timeout_seconds: Number(timeout), max_artifact_bytes: 1048576 };
    await start("evaluation", view.digest, { requirement_digest: requirement, budget, seed: 0 });
  };
  const reconcileEvaluation=async(job:Evaluation)=>{
   if(!studio.session||!view)return;
   await api(`${root}/evaluations/${encodeURIComponent(job.id)}/${job.state==="pending"?"retry":"refresh"}`,{method:"POST",body:"{}"},studio.session.csrf);
   await load(view.digest);
  };
  const cancelEvaluation=async(job:Evaluation)=>{
   if(!studio.session||!view)return;
   if(await studio.ask("Cancel evaluation", "Stop this evaluation? Dispatched work may still be reconciling and charged.", ["Keep evaluation","Cancel evaluation"])!=="Cancel evaluation")return;
   await api(`${root}/evaluations/${encodeURIComponent(job.id)}/cancel`,{method:"POST",body:"{}"},studio.session.csrf);
   await load(view.digest);
  };
  return <section className="integration-review" aria-label={tr("Integration review")}>
    <h2>{tr("Integration review")}</h2>
    <p>{tr("Prepare committed changes against main. Saved but uncommitted edits are excluded.")}</p>
    <button disabled={mutationBlocked || conflictBlocked} onClick={() => void run(() => prepare())}>{tr("Prepare integration")}</button>
    <button disabled={busy || conflictBlocked} onClick={() => { hideEvidence(); setError(""); setReloadRevision(value => value + 1); }}>{tr("Reload integration review")}</button>
    {view?.acceptance === "not_accepted" && view.identity.sources.length === 1 && !view.identity.selections?.length && <button disabled={mutationBlocked} onClick={() => void run(async () => { if (await studio.ask("Rebind current policy", "Replace retained evaluation requirements with current policy? This requires a new approval.", ["Keep current requirements", "Rebind current policy"]) === "Rebind current policy") await prepare(view.digest); })}>{tr("Rebind current policy")}</button>}
    {conflictBlocked && <p role="status">{tr("Save or discard local conflict work before replacing this workspace.")}</p>}
    {(composition.length > 0 || compositionNext || compositionLoading) && <section aria-label={tr("Compose selected changes")}>
      <h3>{tr("Compose selected changes")}</h3>
      <p>{tr("Freeze committed paths from more than one branch into one reviewable integration. Unselected paths remain deferred.")}</p>
      {compositionLoading && <p role="status">{tr("Loading…")}</p>}
      {composition.map(option => <fieldset key={option.branch.id}>
        <legend>{option.branch.name}</legend>
        <p>{tr("Committed head")}: <code>{option.branch.head}</code></p>
        {option.total !== undefined && <>
          <p>{tr("Showing {loaded} of {total} committed paths.", {loaded: option.changes.length, total: option.total})} {tr("Selected paths")}: {(selectedComposition[compositionKey(option.branch)] ?? []).length}</p>
          <button disabled={mutationBlocked || compositionLoading} onClick={() => setSelectedComposition(previous => ({...previous, [compositionKey(option.branch)]: option.changes.map(change => change.path)}))}>{tr("Select loaded paths")}</button>
          <button disabled={mutationBlocked || compositionLoading} onClick={() => setSelectedComposition(previous => ({...previous, [compositionKey(option.branch)]: []}))}>{tr("Clear selected paths")}</button>
        </>}
        {option.total === 0 ? <p>{tr("No committed changes")}</p> : option.changes.map(change => <label key={change.path}>
          <input type="checkbox" disabled={mutationBlocked} checked={(selectedComposition[compositionKey(option.branch)] ?? []).includes(change.path)} onChange={event => setSelectedComposition(previous => ({ ...previous, [compositionKey(option.branch)]: event.target.checked ? [...(previous[compositionKey(option.branch)] ?? []), change.path] : (previous[compositionKey(option.branch)] ?? []).filter(path => path !== change.path) }))} />
          <code>{change.path}</code> · {tr(change.change)}
        </label>)}
        {(option.total === undefined || option.next) && <button disabled={busy || compositionLoading} onClick={() => void run(() => loadCompositionPaths(option))}>{tr(option.total === undefined ? "Load committed paths" : "More committed paths")}</button>}
      </fieldset>)}
      {compositionNext && <button disabled={busy || compositionLoading} onClick={() => void run(loadCompositionBranches)}>{tr("More source branches")}</button>}
      <p>{tr("Only selected paths enter this composition. Newly loaded paths are not selected automatically.")}</p>
      <button disabled={mutationBlocked || compositionLoading || conflictBlocked || composition.every(option => (selectedComposition[compositionKey(option.branch)] ?? []).length === 0)} onClick={() => void run(compose)}>{tr("Prepare selected composition")}</button>
    </section>}
    {compositionResult.length > 0 && <ul aria-label={tr("Composition selection result")}>{compositionResult.map(selection => <li key={selection.branch_id}>
        <p><code>{selection.branch_id}</code></p>
        <p>{tr("Selected paths")}: {selection.selected_paths.join(", ")}</p>
        <p>{tr("Deferred")}: {selection.deferred_paths?.join(", ") || tr("None")}</p>
        <p><a href={`?${new URLSearchParams({ branch: selection.branch_id, view: "history", history_head: selection.head, integration: view!.digest })}`}>{tr("Original source history")}</a> · <code>{selection.head}</code></p>
        <p><a href={`?${new URLSearchParams({ branch: selection.branch_id, view: "history", history_head: selection.candidate_commit, integration: view!.digest })}`}>{tr("Selected candidate history")}</a> · <code>{selection.candidate_commit}</code></p>
        {!!selection.deferred_paths?.length && <p>{tr("Deferred changes remain on the original branch. Prepare that branch again to review them separately.")}</p>}
      </li>)}</ul>}
    {error && <p role="alert">{tr(error)}</p>}{storageError && <p role="alert">{tr(storageError)}</p>}
    {recoveryReady && <>
      {invalidRecovery && <p role="alert">{tr("Local integration recovery is invalid. Discard it before starting another operation.")}</p>}
      {pending && <section aria-label={tr("Pending integration operation")}><p>{tr("Integration operation is unconfirmed. Recover the original request before starting another action.")}</p><p>{tr(operationLabels[pending.action])} · <code>{pending.digest}</code></p><button disabled={busy || conflictBlocked} onClick={() => void run(() => execute(pending))}>{tr("Recover integration operation")}</button></section>}
      {(pending || invalidRecovery) && <button disabled={busy || conflictBlocked} onClick={() => void run(discardRecovery)}>{tr("Discard integration recovery")}</button>}
    </>}
    {conflicts.length > 0 && !workspace && <ul>{conflicts.map(conflict => <li key={conflict.path}><code>{conflict.path}</code> — {tr(conflict.reason)}</li>)}</ul>}
    {replacementWorkspace && <p role="status">{tr("Replacement saved to the working draft. Commit saved draft, then prepare integration again.")} <a href={`?${new URLSearchParams({ branch: branch.id, conflict: replacementWorkspace })}`}>{tr("Earlier conflict workspace")}</a></p>}
    {workspace && <ConflictEditor key={`${branch.library_id}:${workspace}`} library={branch.library_id} id={workspace} onBlockedChange={setConflictBlocked} onReplacement={() => { setReplacementWorkspace(workspace); setWorkspace(""); setConflicts([]); const url = new URL(location.href); url.searchParams.delete("conflict"); history.replaceState(null, "", url); studio.changed(); }} onComplete={digest=>{setWorkspace("");setConflicts([]);void run(()=>load(digest));}} />}
    {view && <>
      <section aria-label={tr("Evaluation checks")}>
       <h3>{tr("Evaluation checks")}</h3>
       {view.evaluation === "not_requested" ? <p>{tr("Evaluation is off. No benchmark result was requested.")}</p> : <>
        <p>{tr(view.evaluation==="pass"?"Evaluation evidence passed for this exact integrated result.":view.identity.checks.some(check=>check.mode==="required")?"Required checks need passing evidence for this exact integrated result.":"Informational checks do not block approval or merge.")}</p>
        <div className="evaluation-budget">
         <label>{tr("Evaluation token limit")} <input type="number" min="1" value={tokens} onChange={event=>setTokens(event.target.value)} disabled={mutationBlocked}/></label>
         <label>{tr("Evaluation cost limit (micros)")} <input type="number" min="0" value={cost} onChange={event=>setCost(event.target.value)} disabled={mutationBlocked}/></label>
         <label>{tr("Evaluation timeout (seconds)")} <input type="number" min="1" value={timeout} onChange={event=>setTimeoutSeconds(event.target.value)} disabled={mutationBlocked}/></label>
        </div>
        <ul>{view.identity.checks.map(check => <li key={check.digest}>
         <strong>{tr(check.mode === "required" ? "Required evaluation" : "Informational evaluation")}</strong> · <code>{check.path}</code>
         <p>{tr("Evaluation profile")}: {check.profile.id} · {check.profile.revision}</p>
         <p>{tr("Evaluation service")}: {check.service.id} · {check.service.revision}</p>
         <p>{tr("Reference strategy")}: {tr(check.reference_strategy)} {check.reference && <code>{check.reference.commit_id}</code>}</p>
         <p>{tr("Policy")}: <code>{check.policy_id}</code> · {check.policy_revision}</p>
         {view.evaluations.filter(job=>job.requirement_digest===check.digest).map(job=><div key={job.id}><p><code>{job.id}</code> {job.group_id && <a href={`/evolution-space/groups/${encodeURIComponent(job.group_id)}/evaluations/${encodeURIComponent(job.id)}/`}>{tr("Open evaluation report")}</a>} · {tr(job.state)} · {tr(job.outcome)}</p>{(job.state==="pending"||job.state==="admitted"||job.state==="cancelling")&&<button disabled={mutationBlocked} onClick={()=>void run(()=>reconcileEvaluation(job))}>{tr(job.state==="pending"?"Retry evaluation admission":"Refresh evaluation")}</button>}{(job.state==="pending"||job.state==="admitted")&&<button disabled={mutationBlocked} onClick={()=>void run(()=>cancelEvaluation(job))}>{tr("Cancel evaluation")}</button>}{job.state==="cancelling"&&<p>{tr("Cancellation requested; spending remains reserved until reconciliation finishes.")}</p>}</div>)}
         <button disabled={mutationBlocked||view.evaluations.some(job=>job.requirement_digest===check.digest&&(job.state==="pending"||job.state==="admitted"||job.state==="cancelling"))} onClick={()=>void run(()=>requestEvaluation(check.digest))}>{tr("Request evaluation")}</button>
        </li>)}</ul>
       </>}
      </section>
      <p>{tr(view.acceptance === "accepted" ? "Accepted commit" : view.readiness === "ready_for_review" ? "Ready for expert review" : "Integration needs attention")} · <code>{view.accepted_commit ?? view.identity.result.commit_id}</code></p>
      <ul>{changes.map(change => <li key={change.path}><button disabled={busy} onClick={() => void run(() => inspect(change))}>{tr(change.change)}: {change.path}</button></li>)}</ul>
      {next && <button disabled={busy} onClick={() => void run(async () => { const abort = beginRead(), revision = evidenceRevision.current; try { const page = await api<{ changes: Change[]; next: string }>(`${root}/integrations/${encodeURIComponent(view.digest)}/changes?${new URLSearchParams({ after: next })}`, { signal: abort.signal }); if (!abort.signal.aborted && revision === evidenceRevision.current) { setChanges(items => [...items, ...page.changes]); setNext(page.next); } } catch (cause) { if (!abort.signal.aborted) hideEvidence(); throw cause; } })}>{tr("Load more")}</button>}
      {file && <section aria-label={tr("Integrated file comparison")}><h3>{file.path}</h3>{(["main", "result"] as const).map(side => {
        const preview = file[side];
        return <section key={side} aria-label={tr(side === "main" ? "Main before merge" : "Integrated result")}>
          <h4>{tr(side === "main" ? "Main before merge" : "Integrated result")}</h4>
          {!preview ? <p>{tr("File absent")}</p> : <>
            <p><code>{preview.commit_id}</code></p><p>{tr(preview.entry.kind === "file" ? "File" : "Directory")} · {bytes(preview.entry.size)}</p><code>{preview.entry.digest}</code>
            <pre>{preview.text ?? tr(preview.preview === "binary" ? "Binary file: text preview unavailable." : preview.preview === "too_large" ? "File exceeds the 1 MiB text preview limit." : "Directory")}</pre>
            {preview.entry.kind === "file" && <a href={`${base}/api/v1${root}/commits/${preview.commit_id}/content?${new URLSearchParams({ path: file.path })}`}>{tr("Download exact file")}</a>}
          </>}
        </section>;
      })}</section>}
      {view.reviews.map(review => <p key={review.id}>{tr(verdictLabel[review.verdict] ?? review.verdict)}: {review.rationale}</p>)}
      {view.acceptance === "accepted" && <section aria-label={tr("Publish accepted commit")}>
        <p>{tr("Acceptance is complete. Publishing creates a version; it does not deploy to Projects.")}</p>
        <label>{tr("Version label")} <input value={label} disabled={mutationBlocked} onChange={event => setLabel(event.target.value)} /></label>
        <label>{tr("Release note")} <textarea value={note} disabled={mutationBlocked} onChange={event => setNote(event.target.value)} /></label>
        {/* A publication of this commit is under way, or its state could not be
            confirmed: another one is not started until the state is read. */}
        <button disabled={mutationBlocked || !label.trim() || (["pending", "validating"].includes(release?.state ?? "") || !!stale)} onClick={() => void run(publish)}>{tr("Publish accepted commit")}</button>
        {release && <p role="status">{release.label}: {tr(release.state)}{release.error ? ` · ${tr(release.error)}` : ""}{stale && ` · ${tr("This state may be out of date. It is refreshed automatically.")}`}</p>}
      </section>}
      {view.acceptance === "not_accepted" && <>
        <label>{tr("Review rationale")} <textarea value={rationale} onChange={event => setRationale(event.target.value)} disabled={mutationBlocked} /></label>
        <button className="secondary" disabled={mutationBlocked || view.readiness !== "ready_for_review"} onClick={() => void run(() => review("approve"))}>{tr("Approve integration")}</button>
        <button className="secondary" disabled={mutationBlocked || !rationale.trim()} onClick={() => void run(() => review("changes_requested"))}>{tr("Request changes")}</button>
        <button className="danger" disabled={mutationBlocked || !rationale.trim()} onClick={() => void run(() => review("reject"))}>{tr("Reject integration")}</button>
        <button className="primary" disabled={mutationBlocked || view.readiness !== "ready_for_review" || !currentReviews(view.reviews).some(review => review.verdict === "approve")} onClick={() => void run(merge)}>{tr("Merge approved integration")}</button>
        <p className="hint" role="status">{view.readiness !== "ready_for_review" ? tr("Approval and merge open once required checks pass and the result is current with main.") : !currentReviews(view.reviews).some(review => review.verdict === "approve") ? tr("Merge opens after an approval of this exact result.") : tr("Ready to merge into main.")}{!rationale.trim() && " " + tr("Requesting changes or rejecting needs a rationale.")}</p>
      </>}
    </>}
  </section>;
}

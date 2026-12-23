import { test, expect, type Page, type Route } from "@playwright/test";
import { collectPageErrors } from "./page-errors";
import { openStudio } from "./fixture";

// Every GET that matches the pattern is answered with the given status until
// `restore` is called; other requests reach the server. `failed` counts the
// reads that were answered that way.
const failReads = (page: Page, pattern: string, status = 503) => {
  const outage = { failed: 0, restore: () => { failing = false; } };
  let failing = true;
  void page.route(pattern, async (route: Route) => {
    if (!failing || route.request().method() !== "GET") return route.continue();
    outage.failed++;
    const response = await route.fetch();
    return route.fulfill({ response, status, body: JSON.stringify({ error: "storage_unavailable" }) });
  });
  return outage;
};

// A branch with one committed file, merged into main, and a version published
// from the merge. It returns what the two tests look at.
async function arrange(page: Page) {
  const studio = await openStudio(page);
  const { headers } = studio;
  const library = await studio.library(`Polls ${crypto.randomUUID()}`);
  const root = `/volumes-studio/api/v1/libraries/${library.id}`;
  const post = async (suffix: string, data: object) => { const response = await page.request.post(root + suffix, { headers, data: { request_id: crypto.randomUUID(), ...data } }); expect(response.ok(), await response.text()).toBe(true); return response.json(); };
  const main = await (await page.request.get(`${root}/main`)).json();
  const branch = await post("/branches", { name: "Polls draft", base_commit: main.commit_id });
  await post(`/branches/${branch.id}/draft/text`, { expected_head: branch.head, expected_revision: 1, path: "lesson.md", text: "Held through a failed read" });
  const commit = await post(`/branches/${branch.id}/commits`, { expected_head: branch.head, expected_revision: 2, message: "Polls content" });
  const prepared = await post("/integrations/prepare", { branch_id: branch.id, expected_head: commit.commit_id, expected_main: main.commit_id, expected_policy_revision: 1 });
  await post("/integrations/reviews", { prepared_digest: prepared.digest, verdict: "approve" });
  const merge = await post("/integrations/merge", { prepared_digest: prepared.digest, expected_main: main.commit_id });
  const release = await post("/versions", { accepted_commit: merge.accepted_commit, label: "Held release", note: "Polls release note" });
  return { library, root, branch, prepared, release };
}

for (const width of [390, 1440]) test(`the versions page keeps its list through a failed read at ${width}px`, async ({ page }) => {
  await page.setViewportSize({ width, height: 1000 });
  const errors = collectPageErrors(page);
  const { library, root, release } = await arrange(page);
  // The section has no accessible name; its list is located by its class.
  const list = page.locator(".versions-view");
  const version = page.getByRole("button", { name: "Held release", exact: true });
  const notice = list.locator("p.notice[role=status]").filter({ hasText: "may be out of date" });
  await page.goto(`/volumes-studio/libraries/${library.id}?view=versions`);
  // Publication validation runs in the background and is slower on loaded runners.
  await expect(version).toBeVisible({ timeout: 30000 });
  await version.press("Enter");
  const details = page.getByRole("dialog", { name: "Version details", exact: true });
  await expect(details).toContainText("Polls release note");
  const shown = await list.locator("tbody tr .badge").textContent();
  expect(shown).toBeTruthy();

  // The reads fail. The list and the open details stay on the screen.
  const outage = failReads(page, `**${root}/versions?*`);
  await expect.poll(() => outage.failed).toBeGreaterThan(0);
  // The open dialog hides the rest of the page from the accessibility tree, so
  // the list behind it is read from the document.
  await expect(details).toContainText("Polls release note");
  await expect(list.locator("tbody tr")).toHaveCount(1);
  await expect(list.locator("tbody tr .badge")).toHaveText(shown!);
  await expect(list.locator("tbody tr button.text-action")).toHaveText("Held release");
  await expect(list.locator("p.notice[role=status]")).toContainText("may be out of date");
  await expect(list.locator("p.notice[role=alert]")).toHaveCount(0);
  // The dialog is closed; the list behind it shows the same row.
  await page.getByRole("button", { name: "Close dialog", exact: true }).click();
  await expect(version).toBeVisible();
  // The reads succeed again; the next poll removes the notice.
  outage.restore();
  await expect(notice).toHaveCount(0, { timeout: 10000 });
  await expect(version).toBeVisible();
  // A read that succeeds replaces what was shown: the release was published
  // while the reads failed.
  await expect(list.locator("tbody tr .badge")).toHaveText("published");
  await page.unroute(`**${root}/versions?*`);
  expect((await page.request.get(`${root}/versions/${release.id}`)).ok()).toBe(true);

  // A first read that fails has nothing to keep: the page says that the list
  // is unavailable, and not that what is shown may be out of date. The tab is
  // opened during the outage, so the versions page starts with no list.
  const views = page.getByRole("navigation", { name: "Library views", exact: true });
  await views.getByRole("button", { name: "Files", exact: true }).click();
  const first = failReads(page, `**${root}/versions?*`);
  await views.getByRole("button", { name: "Versions", exact: true }).click();
  await expect.poll(() => first.failed).toBeGreaterThan(0);
  await expect(list.locator("p.notice[role=alert]")).toContainText("Versions are unavailable.");
  await expect(list.locator("p.notice[role=status]")).toHaveCount(0);
  await expect(list.locator("tbody tr")).toHaveCount(0);
  // The reads succeed again: the list returns and the alert goes away.
  first.restore();
  await expect(version).toBeVisible({ timeout: 10000 });
  await expect(list.locator("p.notice[role=alert]")).toHaveCount(0);
  await page.unroute(`**${root}/versions?*`);
  expect(errors).toEqual([]);
});

for (const width of [390, 1440]) test(`a failed read after a change of the filters does not leave the list of the earlier filters at ${width}px`, async ({ page }) => {
  await page.setViewportSize({ width, height: 1000 });
  const errors = collectPageErrors(page);
  const { library, root } = await arrange(page);
  const list = page.locator(".versions-view");
  await page.goto(`/volumes-studio/libraries/${library.id}?view=versions`);
  await expect(list.locator("tbody tr")).toHaveCount(1);

  // The filter is changed and the read it causes fails. The list on the screen
  // was read with the earlier filter, so it is not kept as out of date: the
  // page says that the versions are unavailable.
  const outage = failReads(page, `**${root}/versions?*`);
  const status = list.getByRole("combobox", { name: "Version status" });
  await status.click();
  await page.getByRole("option", { name: "retired", exact: true }).click();
  await expect.poll(() => outage.failed).toBeGreaterThan(0);
  await expect(list.locator("p.notice[role=alert]")).toContainText("Versions are unavailable.");
  await expect(list.locator("p.notice[role=status]")).toHaveCount(0);
  await expect(list.locator("tbody tr")).toHaveCount(0);
  // The reads succeed again: the list of the new filter arrives, and it is empty,
  // because the release is published and not retired.
  outage.restore();
  await expect(list.locator("p.notice[role=alert]")).toHaveCount(0);
  await expect(list.locator("tbody tr")).toHaveCount(0);
  await page.unroute(`**${root}/versions?*`);
  expect(errors).toEqual([]);
});

test("a poll that was in flight when Refresh was pressed does not mark the list after the read of Refresh", async ({ page }) => {
  const errors = collectPageErrors(page);
  const { library, root } = await arrange(page);
  const list = page.locator(".versions-view");
  const notice = list.locator("p.notice[role=status]").filter({ hasText: "may be out of date" });
  await page.goto(`/volumes-studio/libraries/${library.id}?view=versions`);
  await expect(list.locator("tbody tr")).toHaveCount(1);
  // One poll fails, which marks the list and offers Refresh.
  let seen = 0;
  let failHeld!: () => void;
  const held = new Promise<void>((resolve) => { failHeld = resolve; });
  const fail = { status: 503, contentType: "application/json", body: JSON.stringify({ error: "storage_unavailable" }) };
  // The versions page reads the list with the filters of the page. Another
  // part of Studio reads it with a limit; that read is not answered here.
  await page.route(`**${root}/versions?*`, async (route: Route) => {
    if (route.request().method() !== "GET" || !new URL(route.request().url()).searchParams.has("status")) return route.continue();
    seen++;
    // The poll that is in flight when Refresh is pressed is held and fails.
    // The poll after that is held until the end, so that a mark left by the
    // one that failed would still be there to be seen.
    if (seen === 2) { await held; return route.fulfill(fail); }
    if (seen === 4) return new Promise<void>(() => {});
    return seen === 1 ? route.fulfill(fail) : route.continue();
  });
  await expect(notice).toBeVisible();
  await expect.poll(() => seen).toBe(2);
  // The read of Refresh is the next one to arrive, and it succeeds.
  const refreshed = page.waitForResponse((response) => response.url().includes(`${root}/versions?`) && response.url().includes("status=") && response.request().method() === "GET" && response.ok());
  await list.getByRole("button", { name: "Refresh", exact: true }).click();
  await refreshed;
  await expect(notice).toHaveCount(0);
  // The read that was in flight fails after the read of Refresh has answered.
  failHeld();
  await expect.poll(() => seen).toBe(4);
  // Its failure is dropped with the read: it does not mark the list again.
  await expect(notice).toHaveCount(0);
  await expect(list.locator("tbody tr")).toHaveCount(1);
  await page.unroute(`**${root}/versions?*`);
  expect(errors).toEqual([]);
});
for (const status of [403, 404]) test(`the versions page drops its list when the server answers ${status}`, async ({ page }) => {
  const errors = collectPageErrors(page);
  const { library, root } = await arrange(page);
  const list = page.locator(".versions-view");
  await page.goto(`/volumes-studio/libraries/${library.id}?view=versions`);
  await expect(list.locator("tbody tr")).toHaveCount(1);
  // The server says the list may no longer be read, or that it does not exist.
  // What was shown is not kept: it says why it was dropped.
  const outage = failReads(page, `**${root}/versions?*`, status);
  await expect.poll(() => outage.failed).toBeGreaterThan(0);
  await expect(list.locator("p.notice[role=alert]")).toBeVisible();
  await expect(list.locator("p.notice[role=status]")).toHaveCount(0);
  await expect(list.locator("tbody tr")).toHaveCount(0);
  await page.unroute(`**${root}/versions?*`);
  outage.restore();
  expect(errors).toEqual([]);
});

test("the integration review drops its evidence when the release can no longer be read", async ({ page }) => {
  const errors = collectPageErrors(page);
  const { library, root, branch, prepared, release } = await arrange(page);
  // The first read of the release is answered as pending, so that the page polls it.
  const releaseRead = `**${root}/versions/${release.id}`;
  let answers = 0;
  await page.route(releaseRead, async (route: Route) => {
    answers++;
    if (answers === 1) return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ ...release, state: "pending" }) });
    return route.fulfill({ status: 404, contentType: "application/json", body: JSON.stringify({ error: "not_found" }) });
  });
  await page.goto(`/volumes-studio/libraries/${library.id}?branch=${branch.id}&view=review&integration=${encodeURIComponent(prepared.digest)}&publication=${release.id}`);
  const review = page.getByRole("region", { name: "Integration review", exact: true });
  const held = review.getByRole("region", { name: "Publish accepted commit", exact: true }).getByRole("status");
  await expect(held).toContainText("Held release: pending");
  // A poll of the release answers that the release does not exist. The
  // evidence is dropped, and the review says that it is unavailable; it is
  // not kept as possibly out of date.
  await expect(review.getByRole("alert")).toContainText("Integration evidence is unavailable.");
  await expect(review.getByRole("region", { name: "Evaluation checks", exact: true })).toHaveCount(0);
  await expect(review.getByRole("status").filter({ hasText: "may be out of date" })).toHaveCount(0);
  await page.unroute(releaseRead);
  expect(errors).toEqual([]);
});

for (const width of [390, 1440]) test(`the integration review keeps its evidence through a failed poll at ${width}px`, async ({ page }) => {
  await page.setViewportSize({ width, height: 1000 });
  const errors = collectPageErrors(page);
  const { library, root, branch, prepared, release } = await arrange(page);
  // Publication validation finishes in about a second. The first read of the
  // release is answered as pending, so that the page polls it.
  const releaseRead = `**${root}/versions/${release.id}`;
  let answers = 0;
  // The reads of the poll after the first do not answer for a while: a read
  // that is in flight holds the next ones back, so across more than two
  // intervals of the poll there is one and no other. `release` is then let go.
  let inFlight = 0, letGo: (() => void) | undefined;
  const hold: (route: Route) => Promise<void> = async (route: Route) => {
    answers++;
    if (answers === 1) return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ ...release, state: "pending" }) });
    inFlight++;
    await new Promise<void>(resolve => { letGo = resolve; });
    if (route.request().isNavigationRequest()) return;
    return route.fulfill({ status: 503, contentType: "application/json", body: JSON.stringify({ error: "storage_unavailable" }) });
  };
  await page.route(releaseRead, hold);
  await page.goto(`/volumes-studio/libraries/${library.id}?branch=${branch.id}&view=review&integration=${encodeURIComponent(prepared.digest)}&publication=${release.id}`);
  const review = page.getByRole("region", { name: "Integration review", exact: true });
  const publish = review.getByRole("region", { name: "Publish accepted commit", exact: true });
  const held = publish.getByRole("status");
  const notice = review.getByRole("status").filter({ hasText: "may be out of date" });
  await expect(held).toContainText("Held release: pending");
  await expect.poll(() => inFlight).toBe(1);
  // Five seconds is time the test is about: the poll reads every two seconds.
  await page.waitForTimeout(5000);
  expect(inFlight).toBe(1);
  // The read in flight is answered with a failure, as the reads after it are.
  // The route that fails them is registered before the read is let go: a read
  // sent after the route that holds it is removed, and before the other is
  // registered, would be answered by the server and replace the state on the
  // screen. The new route does not reach the read in flight, which the route
  // that holds it already has. That route alone is removed, by its handler:
  // removed by its pattern, it would take the route that fails the reads.
  const outage = failReads(page, releaseRead);
  letGo!();
  await expect(held).toContainText("This state may be out of date.");
  await page.unroute(releaseRead, hold);

  // One poll fails. The evidence and the release stay on the screen.
  let polls = 0;
  page.on("request", request => { if (request.method() === "GET" && request.url().endsWith(`/versions/${release.id}`)) polls++; });
  await expect.poll(() => outage.failed).toBeGreaterThan(0);
  await expect(held).toContainText("Held release: pending");
  await expect(held).toContainText("This state may be out of date.");
  await expect(review.getByRole("region", { name: "Evaluation checks", exact: true })).toBeVisible();
  await expect(review.getByRole("button", { name: "added: lesson.md", exact: true })).toBeVisible();
  await expect(notice).toBeVisible();
  await expect(review.getByRole("alert")).toHaveCount(0);
  // The poll is not stopped: the failed reads are counted on every tick.
  const before = outage.failed;
  await expect.poll(() => outage.failed, { timeout: 8000 }).toBeGreaterThan(before);
  expect(polls).toBeGreaterThan(1);
  // While the tab is hidden, a tick of the poll reads nothing. A browser test
  // cannot hide its tab, so the document is marked hidden for the check.
  await page.evaluate(() => Object.defineProperty(document, "hidden", { configurable: true, get: () => true }));
  const hidden = outage.failed;
  await page.waitForTimeout(5000);
  expect(outage.failed).toBe(hidden);
  await page.evaluate(() => { delete (document as unknown as { hidden?: boolean }).hidden; document.dispatchEvent(new Event("visibilitychange")); });
  // Shown again, the release is read at once, without waiting for the next tick.
  await expect.poll(() => outage.failed, { timeout: 3000 }).toBeGreaterThan(hidden);
  // The server has published the release meanwhile. The reads succeed again,
  // and the next poll replaces the state and removes the notice.
  outage.restore();
  await expect(held).toContainText("Held release: published");
  await expect(notice).toHaveCount(0);
  await page.unroute(releaseRead);
  expect(errors).toEqual([]);
});

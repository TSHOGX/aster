import { expect, test } from "@playwright/test";
import { workspaceFixture } from "./fixture";
test("unrelated writes skip the selected body; rotations preserve representation and edits", async ({
  page,
}) => {
  const f = await workspaceFixture(page);
  await page.addInitScript(() => {
    let urls = 0;
    const create = URL.createObjectURL.bind(URL);
    URL.createObjectURL = (blob) => {
      urls++;
      return create(blob);
    };
    Object.defineProperty(window, "fixtureURLs", { get: () => urls });
  });
  const urls = () =>
    page.evaluate(() => Reflect.get(window, "fixtureURLs") as number);
  const emit = (data: object | string) =>
    page.evaluate(
      (data) =>
        window.dispatchEvent(
          new CustomEvent("fixture-file-event", { detail: data }),
        ),
      data,
    );
  // When the file is opened, the page reads it and lists its folders several
  // times on its own, the last of them with the validation that the file
  // watch makes when it attaches. Which folder it lists last depends on the
  // order of the events, so the baseline waits for the validation and then
  // until no read has arrived for a moment.
  let contentReads = 0;
  const validated = page.waitForResponse(
    (response) =>
      response.url().includes("/files/content?path=reports%2Fsummary.md") &&
      response.request().method() === "GET" &&
      ++contentReads === 3,
  );
  const settled = validated.then(async () => {
    for (let last = -1; last !== f.calls.length; ) {
      last = f.calls.length;
      await page.waitForTimeout(200);
    }
  });
  await page.goto("/?project=battery&session=analysis");
  await page.getByRole("link", { name: "the research report" }).click();
  await expect(page.locator(".file-markdown")).toContainText(
    "Cycle performance report",
  );
  await settled;
  const count = await urls();
  const reads = () =>
    f.calls.filter(
      (c) => c.path.endsWith("/files/content") && c.method === "GET",
    ).length;
  const initial = reads();
  for (let i = 0; i < 100; i++)
    await emit({
      path: `other/${i}.md`,
      operation: "write",
      entry_type: "file",
    });
  // A time in which the unrelated writes must not cause a content read.
  await page.waitForTimeout(300);
  expect(reads()).toBe(initial);
  for (let i = 0; i < 2; i++) {
    await page.evaluate(() =>
      window.dispatchEvent(
        new CustomEvent("fixture-resource-event", {
          detail: { transport: "rotate" },
        }),
      ),
    );
    // A time in which a rotation must not read the file or create a URL.
    await page.waitForTimeout(200);
    expect(reads()).toBe(initial);
    expect(await urls()).toBe(count);
  }
  await emit({ reset: true, reason: "overflow" });
  await expect.poll(reads).toBe(initial + 1);
  await page.getByLabel("File actions", { exact: true }).click();
  await page.getByRole("menuitem", { name: "Edit text", exact: true }).click();
  await page
    .getByLabel("Edit reports/summary.md", { exact: true })
    .fill("local unsaved draft");
  await emit("connection-error");
  await emit({ reset: true, reason: "attachment" });
  // A time in which a reset while disconnected must not mark the draft changed.
  await page.waitForTimeout(300);
  await expect(
    page.getByText("Files changed. Your unsaved text has been kept.", {
      exact: true,
    }),
  ).toHaveCount(0);
  await emit("connection-open");
  // Reconnect uses jittered backoff; emit a write only after an actual source
  // has reattached, rather than relying on a fixed delay near that boundary.
  await expect
    .poll(() =>
      page.evaluate(() => Reflect.get(window, "fixtureReadyResources")),
    )
    .toBeGreaterThan(0);
  f.files["reports/summary.md"] = f.files["reports/summary.md"].replace(
    "Cycle",
    "Other",
  );
  await emit({
    path: "reports/summary.md",
    operation: "write",
    entry_type: "file",
  });
  await expect(
    page.getByText("Files changed. Your unsaved text has been kept.", {
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByLabel("Edit reports/summary.md", { exact: true }),
  ).toContainText("local unsaved draft");
});

test("repeated reconnect failures do not postpone delayed-watch health", async ({
  page,
}) => {
  await workspaceFixture(page);
  await page.clock.install();
  await page.goto("/?project=battery&session=analysis");
  await page.getByRole("link", { name: "the research report" }).click();
  await expect(page.locator(".file-markdown")).toContainText(
    "Cycle performance report",
  );
  await page.clock.pauseAt(new Date(Date.now() + 1000));
  for (let i = 0; i < 3; i++) {
    await page.evaluate(() =>
      window.dispatchEvent(
        new CustomEvent("fixture-file-event", { detail: "connection-error" }),
      ),
    );
    await page.clock.runFor(3000);
  }
  await expect(
    page.getByText("File updates may be delayed. Refresh to check.", {
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByText("Files changed. Your unsaved text has been kept.", {
      exact: true,
    }),
  ).toHaveCount(0);
});

test("conversation hints leave sibling sessions, terminals and files alone", async ({
  page,
}) => {
  const fixture = await workspaceFixture(page);
  // When the file is opened, the page reads it and lists its folders several
  // times on its own, the last of them with the validation that the file
  // watch makes when it attaches. Which folder it lists last depends on the
  // order of the events, so the baseline waits for the validation and then
  // until no read has arrived for a moment.
  let contentReads = 0;
  const validated = page.waitForResponse(
    (response) =>
      response.url().includes("/files/content?path=reports%2Fsummary.md") &&
      response.request().method() === "GET" &&
      ++contentReads === 3,
  );
  const settled = validated.then(async () => {
    for (let last = -1; last !== fixture.calls.length; ) {
      last = fixture.calls.length;
      await page.waitForTimeout(200);
    }
  });
  await page.goto("/?project=battery&session=analysis");
  await page.getByRole("link", { name: "the research report" }).click();
  await expect(page.locator(".file-markdown")).toContainText(
    "Cycle performance report",
  );
  // The baseline is taken after the validation, which is a read of the file.
  await settled;
  const before = fixture.calls.length;
  // The turn navigator reads its index on its own rhythm, which a hint does
  // not change, so its reads are left out of what is compared.
  const caused = () => fixture.calls.slice(before).filter((c) => !c.path.endsWith("/turn-index"));
  await page.evaluate(() =>
    window.dispatchEvent(
      new CustomEvent("fixture-resource-event", {
        detail: { resource_kind: "content", resource_id: "report" },
      }),
    ),
  );
  // A time in which a hint for another session must not cause a request.
  await page.waitForTimeout(150);
  expect(caused()).toEqual([]);
  await page.evaluate(() =>
    window.dispatchEvent(
      new CustomEvent("fixture-resource-event", {
        detail: { resource_kind: "content", resource_id: "analysis" },
      }),
    ),
  );
  await expect.poll(() => caused().length).toBeGreaterThan(0);
  expect(caused().map((c) => c.path)).toEqual([
    "/api/projects/battery/sessions/analysis/view/head",
  ]);
});

for (const event of [
  {
    path: "reports/renamed.md",
    old_path: "reports/summary.md",
    operation: "rename",
    entry_type: "file",
  },
  { path: "reports/summary.md", operation: "remove", entry_type: "file" },
  {
    path: "archive",
    old_path: "reports",
    operation: "rename",
    entry_type: "directory",
  },
])
  for (const editing of [false, true]) {
    test(`external ${event.operation} ${event.entry_type} exposes the missing selected file, editing=${editing}`, async ({
      page,
    }) => {
      await workspaceFixture(page);
      let missing = false;
      await page.route("**/files/content?*", (route) =>
        missing &&
        new URL(route.request().url()).searchParams.get("path") ===
          "reports/summary.md"
          ? route.fulfill({
              status: 404,
              json: { error: "File no longer exists." },
            })
          : route.fallback(),
      );
      await page.goto("/?project=battery&session=analysis");
      await page.getByRole("link", { name: "the research report" }).click();
      await expect(page.locator(".file-markdown")).toContainText(
        "Cycle performance report",
      );
      await expect
        .poll(() =>
          page.evaluate(() => Reflect.get(window, "fixtureReadyResources")),
        )
        .toBeGreaterThan(0);
      if (editing) {
        await page.getByLabel("File actions", { exact: true }).click();
        await page
          .getByRole("menuitem", { name: "Edit text", exact: true })
          .click();
        await page
          .getByLabel("Edit reports/summary.md", { exact: true })
          .fill("Retained unsaved edit");
      }
      missing = true;
      await page.evaluate(
        (event) =>
          window.dispatchEvent(
            new CustomEvent("fixture-file-event", { detail: event }),
          ),
        event,
      );
      if (editing) {
        await expect(
          page.getByText(
            "This file is unavailable. Your unsaved text has been kept.",
            { exact: true },
          ),
        ).toBeVisible();
        await expect(
          page.getByLabel("Edit reports/summary.md", { exact: true }),
        ).toContainText("Retained unsaved edit");
      } else {
        await expect(page.locator(".file-markdown")).toHaveCount(0);
        await expect(
          page.getByRole("region", { name: "File reports/summary.md" }),
        ).toContainText("File no longer exists.");
      }
    });
  }

import { expect, type APIRequestContext, type Page } from "@playwright/test";

// The browser suite runs its specs in parallel. Every test therefore signs in
// with an account of its own, so that a spec which withdraws an authority
// withdraws it from that account only. The account is an administrator because
// creating a library requires the `volumes_studio.create` entitlement, which the
// identity service gives to administrators only, and because creating a library
// gives its creator every Studio action on it.
export const origin = "https://127.0.0.1:18443";
const studio = "/volumes-studio/api/v1";
// The one account the identity fixture starts with. It only creates the
// account of a test; a test never works as this account.
const bootstrap = { username: "studio-admin", password: "browser-fixture-password" };
// A new account receives a temporary password and must replace it before the
// identity service lets it into Studio.
const permanentPassword = "browser-spec-fixture-password";

type Session = { subject: string; issuer: string; csrf: string; can_create_library: boolean };

export type Studio = {
  page: Page;
  request: APIRequestContext;
  /** The Studio session of the account of this test. */
  session: Session;
  /** Headers that authorize a change of the Studio state as this account. */
  headers: { Origin: string; "X-CSRF-Token": string };
  /** Creates a library of this account and returns it. */
  library: (name: string) => Promise<{ id: string; name: string }>;
  /** Sets one Studio grant of this account on a library. `revision` is the revision the grant has now, 0 when it has none. */
  grant: (action: string, effect: string, revision: number, library: { id: string }) => Promise<void>;
  /** Sets the language of the account. `rendered` also waits until the page shows it. */
  language: (value: "en" | "zh", rendered?: boolean) => Promise<void>;
};

// The identity service refuses more than a burst of sign-ins from one address in
// a short time, and every worker of a parallel run signs in from the same
// address. Such a refusal is a pause, not a fault of the test, so it is waited out.
async function signIn(request: APIRequestContext, username: string, password: string) {
  await expect(async () => {
    const response = await request.post("/api/auth/login", { headers: { Origin: origin }, data: { username, password } });
    expect(response.status(), await response.text()).toBe(200);
  }).toPass({ timeout: 20000 });
}

export async function openStudio(page: Page): Promise<Studio> {
  const request = page.request;
  await signIn(request, bootstrap.username, bootstrap.password);
  const username = `studio-spec-${crypto.randomUUID()}`;
  const created = await request.post("/api/admin/users", {
    headers: { Origin: origin },
    data: { request_id: crypto.randomUUID(), username, display_name: "Studio browser spec", role: "admin", group_ids: [] },
  });
  expect(created.status(), await created.text()).toBe(201);
  const account = await created.json();
  await signIn(request, username, account.temporary_password);
  const setup = await request.post("/api/auth/password/setup", { headers: { Origin: origin }, data: { new_password: permanentPassword } });
  expect(setup.status(), await setup.text()).toBe(200);
  // The page follows the account of its request context: both hold the same cookie.
  await page.goto("/volumes-studio/");
  await page.getByRole("link", { name: "Sign in", exact: true }).click();
  await expect(page.getByRole("button", { name: "New library", exact: true })).toBeVisible();
  const session: Session = await (await request.get(`${studio}/session`)).json();
  const headers = { Origin: origin, "X-CSRF-Token": session.csrf };
  return {
    page,
    request,
    session,
    headers,
    library: async name => {
      const response = await request.post(`${studio}/libraries`, { headers, data: { request_id: crypto.randomUUID(), name } });
      expect(response.ok(), await response.text()).toBe(true);
      return response.json();
    },
    grant: async (action, effect, revision, library) => {
      const response = await request.post("/api/admin/studio-grants", {
        headers: { Origin: origin },
        data: { request_id: crypto.randomUUID(), kind: "account", subject_id: session.subject, action, effect, library_id: library.id, expected_revision: revision },
      });
      expect(response.ok(), await response.text()).toBe(true);
    },
    language: async (value, rendered = true) => {
      // The page saves the appearance of a new account when Studio opens. A write
      // that meets it is answered 409, so the revision is read again for each try.
      await expect(async () => {
        const saved = await (await request.get("/api/me/preferences")).json();
        const response = await request.patch("/api/me/preferences", { headers: { Origin: origin }, data: { expected_revision: saved.revision, language: value } });
        expect(response.status(), await response.text()).toBe(200);
      }).toPass({ timeout: 10000 });
      if (rendered) {
        // Studio applies a saved language when the appearance of the account changes in another tab.
        await page.evaluate(id => window.dispatchEvent(new StorageEvent("storage", { key: `account-appearance:${id}` })), session.subject);
        await expect(page.locator("html")).toHaveAttribute("lang", value === "zh" ? "zh-Hans" : "en");
      }
    },
  };
}

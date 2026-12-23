import { type Page } from "@playwright/test";

// Collects the errors the page reports, for a test to end with
// `expect(errors).toEqual([])`.
//
// One message is left out: WebKit reports a request that the page cancelled
// as a page error whose message ends with "due to access control checks.".
// It is not a fault of the application, and every spec of this app used to
// filter it out with a line of its own.
export function collectPageErrors(page: Page) {
  const errors: string[] = [];
  page.on("pageerror", error => { if (!error.message.endsWith("due to access control checks.")) errors.push(error.message); });
  return errors;
}

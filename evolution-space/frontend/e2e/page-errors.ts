import { type Page } from "@playwright/test";

// Collects the errors the page reports, for a test to end with
// `expect(errors).toEqual([])`.
//
// `leftOut` names the messages that are not faults of the application and
// are not collected. A test that changes the layout of a page passes the
// notice the browser gives while it lays the page out again, which such a
// test gets on some browsers.
export function collectPageErrors(page: Page, leftOut?: (message: string) => boolean) {
  const errors: string[] = [];
  page.on("pageerror", error => { if (!leftOut?.(error.message)) errors.push(error.message); });
  return errors;
}

// The notice a browser gives when a layout change makes an observer change
// the layout again in the same frame.
export const layoutNotice = (message: string) => message.startsWith("ResizeObserver loop");

import { type Page } from "@playwright/test";

// Collects the errors the page reports, for a test to end with
// `expect(errors).toEqual([])`.
export function collectPageErrors(page: Page) {
  const errors: string[] = [];
  page.on("pageerror", error => errors.push(error.message));
  return errors;
}

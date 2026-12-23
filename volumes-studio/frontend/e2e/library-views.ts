import { expect, type Page } from "@playwright/test";

// Two steps that many specs of the Studio repeat. Each does only what the
// lines it replaces did: no wait is added and none is left out.

// Opens the Review tab of the Library views navigation.
export async function openReview(page: Page) {
  await page.getByRole("navigation", { name: "Library views", exact: true }).getByRole("button", { name: "Review", exact: true }).click();
}

// Opens the panel that commits the saved draft of a branch. The panel is
// already open in some places where a spec calls this, and a second click on
// its button closes it, so the button is clicked only while it reports that
// the panel is closed. The name of the button is the language of the account:
// "Commit changes" in English and "提交更改" in Chinese.
export async function openCommitPanel(page: Page, name = "Commit changes") {
  const opener = page.getByRole("button", { name, exact: true });
  await expect(opener).toBeVisible();
  if (await opener.getAttribute("aria-expanded") === "false") await opener.click();
}

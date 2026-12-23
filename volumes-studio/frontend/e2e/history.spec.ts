import {test,expect} from "@playwright/test";
import { collectPageErrors } from "./page-errors";
import { openStudio } from "./fixture";
for(const width of [390,1440])test(`immutable history and snapshot comparison at ${width}px`,async({page})=>{
 await page.setViewportSize({width,height:900});
 const errors=collectPageErrors(page);
 const studio=await openStudio(page);
 const {headers,grant,language}=studio;
 const library=await studio.library(`History ${crypto.randomUUID()}`);
 // The creating administrator already owns the library.
 const root=`/volumes-studio/api/v1/libraries/${library.id}`;
 const post=async(path:string,data:object)=>{const response=await page.request.post(root+path,{headers,data});expect(response.ok(),await response.text()).toBeTruthy();return response.json();};
 const main=await(await page.request.get(root+"/main")).json();
 const branch=await post("/branches",{request_id:crypto.randomUUID(),name:"History candidate",base_commit:main.commit_id});
 await post(`/branches/${branch.id}/draft/text`,{request_id:crypto.randomUUID(),expected_head:branch.head,expected_revision:1,path:"note.md",text:"First immutable text"});
 const first=await post(`/branches/${branch.id}/commits`,{request_id:crypto.randomUUID(),expected_head:branch.head,expected_revision:2,message:"First checkpoint"});
 await post(`/branches/${branch.id}/draft/text`,{request_id:crypto.randomUUID(),expected_head:first.commit_id,expected_revision:2,path:"note.md",text:"Second immutable text"});
 const second=await post(`/branches/${branch.id}/commits`,{request_id:crypto.randomUUID(),expected_head:first.commit_id,expected_revision:3,message:"Second checkpoint"});
 let initialArrived!:()=>void, releaseInitial!:()=>void;
 const initialWaiting=new Promise<void>(resolve=>{initialArrived=resolve;}),initialHeld=new Promise<void>(resolve=>{releaseInitial=resolve;});
 await page.route(`**${root}/history?**`,async route=>{
  if(new URL(route.request().url()).searchParams.get("head")!==main.commit_id)return route.continue();
  const response=await route.fetch();initialArrived();await initialHeld;await route.fulfill({response}).catch(()=>{});
 });
 // Let the library list finish loading; WebKit reports a fetch cancelled by navigation as a page error.
 await page.waitForLoadState("networkidle");
 await page.goto(`/volumes-studio/libraries/${library.id}?branch=${branch.id}&view=history`);
 const history=page.getByRole("region",{name:"Commit history and comparison",exact:true});
 await initialWaiting;
 await expect(history.getByRole("button",{name:"Load branch head",exact:true})).toBeDisabled();
 releaseInitial();
 await history.getByRole("button",{name:"Load branch head",exact:true}).click();
 await page.unroute(`**${root}/history?**`);
 await expect(history.getByText("First checkpoint",{exact:true})).toBeVisible();
 await expect(history.getByText("Second checkpoint",{exact:true})).toBeVisible();
 await history.getByLabel("Base commit",{exact:true}).fill(first.commit_id);
 await history.getByLabel("Target commit",{exact:true}).fill(second.commit_id);
 await history.getByRole("button",{name:"Compare snapshots",exact:true}).click();
 await history.getByRole("button",{name:"note.md · changed",exact:true}).click();
 await expect(history.getByLabel("File differences")).toContainText("Second immutable text");
 const download=await page.request.get(await history.getByRole("link",{name:"Download base file",exact:true}).getAttribute("href")||"");
 expect(download.ok()).toBeTruthy();expect(await download.text()).toBe("First immutable text");
 expect(download.headers()["content-security-policy"]).toContain("sandbox");
 // Mutable branch work cannot change the selected immutable comparison.
 await post(`/branches/${branch.id}/draft/text`,{request_id:crypto.randomUUID(),expected_head:second.commit_id,expected_revision:3,path:"note.md",text:"Later mutable draft"});
 await page.reload();
 await expect(history.getByLabel("Base commit",{exact:true})).toHaveValue(first.commit_id);
 await expect(history.getByLabel("Target commit",{exact:true})).toHaveValue(second.commit_id);
 await history.getByRole("button",{name:"note.md · changed",exact:true}).click();
 await expect(history.getByLabel("File differences")).not.toContainText("Later mutable draft");
 try {
  await language("zh");await expect(page.getByRole("region",{name:"提交历史与比较",exact:true})).toBeVisible();
  await expect(page.getByLabel("基准提交",{exact:true})).toHaveValue(first.commit_id);
  expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1)).toBe(true);
 }finally{await language("en");}
 // Current authority failure removes loaded history, file metadata and content.
 await grant("volume.read","deny",1,library);
 await history.getByRole("button",{name:"Compare snapshots",exact:true}).click();
 await expect(history.getByRole("alert")).toContainText("History is unavailable.");
 await expect(history.getByText("First checkpoint",{exact:true})).toHaveCount(0);
 await expect(history.getByRole("region",{name:"Snapshot file comparison",exact:true})).toHaveCount(0);
 expect((await page.request.get(`${root}/commits/${first.commit_id}/content?path=note.md`)).status()).toBe(403);
 await grant("volume.read","allow",2,library);
 await history.getByRole("button",{name:"Retry",exact:true}).click();
 await expect(history.getByText("First checkpoint",{exact:true})).toBeVisible();
 await history.getByRole("button",{name:"note.md · changed",exact:true}).click();
 await expect(history.getByLabel("File differences")).toContainText("Second immutable text");
 expect(errors).toEqual([]);
});

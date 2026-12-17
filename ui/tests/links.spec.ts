import {test,expect} from '@playwright/test';
import {spawn,spawnSync,ChildProcess} from 'node:child_process';
import {mkdtempSync,readFileSync,rmSync,writeFileSync} from 'node:fs';
import {join} from 'node:path';
import {tmpdir} from 'node:os';

const portal='https://du-portal-ui.dataudveksler.app.vd.dk/';
let root:string,url:string,host:ChildProcess;
test.beforeAll(async()=>{
 root=mkdtempSync(join(tmpdir(),'grpvn-ui-links-'));
 const env={...process.env,GRPVN_DB:join(root,'grpvn.db'),GRPVN_STATE:join(root,'state.json'),GRPVN_DATABASE_URL:'',GRPVN_SCOPE:'host'};
 const file=join(root,'example.txt');writeFileSync(file,'Authenticated attachment download.\n');
 const sent=spawnSync(process.env.GRPVN_TEST_BIN||'/private/tmp/grpvn-ui-dev',['--as','link-agent','s','#links','Portal: '+portal+'\n\n[Styled **link**](https://example.test/guide)','--file',file],{env,encoding:'utf8',timeout:30000});expect(sent.status,sent.stderr).toBe(0);
 host=spawn(process.env.GRPVN_TEST_UI_HOST||'/private/tmp/grpvn-ui-testhost',[],{env,stdio:['ignore','pipe','pipe']});
 url=await new Promise<string>((resolve,reject)=>{let output='';const timer=setTimeout(()=>reject(Error('Desktop host did not start')),20000);host.stdout!.on('data',data=>{output+=data;if(output.includes('\n')){clearTimeout(timer);resolve(output.trim());}});host.on('exit',code=>reject(Error('Desktop host exited '+code)));});
});
test.afterAll(async()=>{host?.kill('SIGTERM');if(host)await new Promise<void>(resolve=>{host.once('exit',()=>resolve());setTimeout(resolve,7000);});if(root)rmSync(root,{recursive:true,force:true});});

test('desktop web links use each native bridge; threads, downloads and browser links retain their behavior',async({page,context})=>{
 const errors:string[]=[];page.on('pageerror',error=>errors.push(error.message));
 await page.goto(url);await page.locator('button.channel').filter({hasText:'links'}).click();
 const opened=()=>page.evaluate(()=>(window as any).__links.filter((command:any)=>command.Type==='openExternal'));
 const popups:string[]=[];page.on('popup',popup=>popups.push(popup.url()));
 for(const bridge of ['wails','windows','webkit']){
  await page.evaluate(bridge=>{
   const host=window as any;delete host._wails;delete host.chrome?.webview;delete host.webkit;host.__links=[];
   const send=(message:string)=>{if(message!=='wails:runtime:ready')host.__links.push(JSON.parse(message));};
   if(bridge==='wails')host._wails={invoke:send};
   else if(bridge==='windows'){host.chrome??={};host.chrome.webview={postMessage:send};}
   else host.webkit={messageHandlers:{external:{postMessage:send}}};
  },bridge);
  await page.getByRole('link',{name:portal,exact:true}).click();
  await page.getByRole('link',{name:'Styled link',exact:true}).locator('strong').click();
  await page.getByRole('link',{name:portal,exact:true}).focus();await page.keyboard.press('Enter');
  await page.getByRole('link',{name:portal,exact:true}).click({button:'middle'});
  expect((await opened()).map((command:any)=>command.URL)).toEqual([portal,'https://example.test/guide',portal,portal]);
 }
 expect(popups).toEqual([]);
 // A message link must be handled by the chat before desktop delegation.
 await page.evaluate(()=>{(window as any).__links=[];Object.defineProperty(navigator,'clipboard',{configurable:true,value:{writeText:async(value:string)=>{(window as any).__reference=value;}}});});
 await page.locator('article.message').first().click({button:'right'});await page.getByRole('menuitem',{name:'Copy message link',exact:true}).click();
 const reference=await page.evaluate(()=>(window as any).__reference as string);
 const compose=page.getByRole('textbox',{name:'Message #links'});await compose.fill('[Thread context]('+reference+')');await compose.press('Enter');
 await page.getByRole('link',{name:'Thread context',exact:true}).click();await expect(page.locator('.linked-message')).toContainText('Portal:');expect(await opened()).toEqual([]);
 // Attachment bytes require the webview's own authenticated cookie.
 const downloaded=page.waitForEvent('download');await page.getByRole('link',{name:'Download example.txt',exact:true}).click();const download=await downloaded;
 expect(download.suggestedFilename()).toBe('example.txt');await download.saveAs(join(root,'downloaded.txt'));expect(readFileSync(join(root,'downloaded.txt'),'utf8')).toBe('Authenticated attachment download.\n');expect(await opened()).toEqual([]);
 await page.evaluate(()=>{const host=window as any;delete host._wails;delete host.chrome?.webview;delete host.webkit;});
 await context.route(portal,route=>route.fulfill({contentType:'text/html',body:'<title>Portal fixture</title>'}));
 const popup=page.waitForEvent('popup');await page.getByRole('link',{name:portal,exact:true}).click();const browser=await popup;await browser.waitForLoadState();expect(browser.url()).toBe(portal);await browser.close();expect(errors).toEqual([]);
});

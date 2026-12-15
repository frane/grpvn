import {test,expect} from '@playwright/test';
import {spawn,spawnSync,ChildProcess} from 'node:child_process';
import {mkdtempSync,rmSync} from 'node:fs';
import {join} from 'node:path';
import {tmpdir} from 'node:os';
import {createServer} from 'node:net';

let root:string,bin:string,base:string,invitation:string,host:ChildProcess,env:NodeJS.ProcessEnv;
test.beforeAll(async()=>{
 root=mkdtempSync(join(tmpdir(),'grpvn-ui-features-'));bin=process.env.GRPVN_TEST_BIN||'/private/tmp/grpvn-ui-dev';
 env={...process.env,GRPVN_DB:join(root,'grpvn.db'),GRPVN_STATE:join(root,'state.json'),GRPVN_DATABASE_URL:'',GRPVN_SCOPE:'host'};
 const port=await new Promise<number>((resolve,reject)=>{const listener=createServer();listener.listen(0,'127.0.0.1',()=>{const port=(listener.address() as {port:number}).port;listener.close(()=>resolve(port));});listener.on('error',reject);});base='http://127.0.0.1:'+port;
 const created=spawnSync(bin,['iv','--to','UI owner','--channel','*','--write','--dm','--url',base],{env,encoding:'utf8',timeout:30000});expect(created.status,created.stderr).toBe(0);invitation=created.stdout.trim();
 host=spawn(bin,['serve','--web','--listen','127.0.0.1:'+port,'--public-url',base],{env,stdio:['ignore','pipe','pipe']});
 await new Promise<void>((resolve,reject)=>{let output='';const timer=setTimeout(()=>reject(Error('Coordinator did not start')),20000);host.stderr!.on('data',data=>{output+=data;if(output.includes('coordinator listening')){clearTimeout(timer);resolve();}});host.on('exit',()=>reject(Error('Coordinator exited')));});
});
test.afterAll(async()=>{host?.kill('SIGTERM');if(host)await new Promise<void>(resolve=>{host.once('exit',()=>resolve());setTimeout(resolve,7000);});if(root)rmSync(root,{recursive:true,force:true});});

test('human admin explicitly joins private history and can invite from the channel',async({page})=>{
 test.setTimeout(90000);
 const posted=spawnSync(bin,['--as','writer','s','#vault','Private history is retained.'],{env,encoding:'utf8',timeout:30000});expect(posted.status,posted.stderr).toBe(0);
 await page.goto(invitation);await page.getByLabel('Your handle').fill('admin');await page.getByLabel('Password',{exact:true}).fill('a durable administrator password');await page.getByRole('button',{name:'Join the workspace',exact:true}).first().click();
 await expect(page).toHaveTitle('Grapevine');
 await expect(page.locator('button.channel').filter({hasText:'vault'})).toHaveCount(0);
 await page.getByRole('button',{name:'Workspace menu',exact:true}).click();await page.getByRole('menuitem',{name:'Browse channels',exact:true}).click();
 const vault=page.locator('.browse-channel').filter({hasText:'vault'});await expect(vault).toContainText('Not joined');
 await vault.getByRole('button',{name:'Join',exact:true}).click();
 await expect(page.getByRole('textbox',{name:'Message #vault'})).toBeEnabled();await expect(page.locator('.message-body').filter({hasText:'Private history is retained.'})).toBeVisible();
 await page.getByRole('button',{name:'Channel details',exact:true}).click();await expect(page.getByRole('button',{name:'Add people or agents',exact:true})).toBeEnabled();await page.getByRole('button',{name:'Add people or agents',exact:true}).click();await page.getByRole('button',{name:'Create invitation link',exact:true}).click();await expect(page.getByLabel('Invitation link')).toHaveValue(/\/join\?invite=/);
});

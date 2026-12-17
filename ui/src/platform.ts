// Platform actions stay in the desktop bridge. The browser build uses normal
// browser navigation; the shared chat API never opens programs on a computer.
type NativeWindow = Window & {
  _wails?: { invoke: (message: string) => void };
  chrome?: { webview?: { postMessage: (message: string) => void } };
  webkit?: { messageHandlers?: { external?: { postMessage: (message: string) => void } } };
};
// This app serves its UI from its authenticated loopback host instead of
// Wails' asset server. No bundled Wails runtime is loaded, so explicitly mark
// this document ready before Go's ExecJS can deliver menu/notification events.
export function initializeDesktopBridge(){
 document.addEventListener('click',openDesktopLink);
 document.addEventListener('auxclick',openDesktopLink);
 const host=window as NativeWindow;const ready='wails:runtime:ready';
 if(host._wails?.invoke)host._wails.invoke(ready);
 else if(host.chrome?.webview)host.chrome.webview.postMessage(ready);
 else if(host.webkit?.messageHandlers?.external)host.webkit.messageHandlers.external.postMessage(ready);
}
function openDesktopLink(event:MouseEvent){
 // React handles message/thread links first. A webview cannot service a
 // target=_blank popup, so send remaining web links to the OS browser.
 if(event.defaultPrevented||!isNativeDesktop()||(event.type==='auxclick'?event.button!==1:event.button!==0))return;
 const anchor=event.target instanceof Element?event.target.closest('a[href]'):null;
 if(!(anchor instanceof HTMLAnchorElement)||anchor.hasAttribute('download'))return;
 const href=anchor.getAttribute('href');if(!href||href.startsWith('#'))return;
 let target:URL;try{target=new URL(href,location.href);}catch{return;}
 if(target.protocol!=='https:'&&target.protocol!=='http:')return;
 // These downloads use the webview's authenticated loopback session.
 if(target.origin===location.origin&&target.pathname.startsWith('/v1/files/'))return;
 event.preventDefault();openExternal(target.href);
}
export type TrayState={ready:boolean;count:number;paused:boolean;workspace:string;workspaces:{id:string;label:string}[]};
export function syncTrayState(state:TrayState){
 const host=window as NativeWindow;const message=JSON.stringify({Type:'trayState',Ready:state.ready,Count:state.count,Paused:state.paused,Workspace:state.workspace,Workspaces:state.workspaces.map(source=>({ID:source.id,Label:source.label}))});
 if(host._wails?.invoke)host._wails.invoke(message);
 else if(host.chrome?.webview)host.chrome.webview.postMessage(message);
 else if(host.webkit?.messageHandlers?.external)host.webkit.messageHandlers.external.postMessage(message);
}
export function openExternal(address: string) {
  const target = new URL(address);
  if (target.protocol !== 'https:' && target.protocol !== 'http:') throw new Error('Invalid address');
  const host = window as NativeWindow;
  const message = JSON.stringify({ Type: 'openExternal', URL: target.href });
  if (host._wails?.invoke) host._wails.invoke(message);
  else if (host.chrome?.webview) host.chrome.webview.postMessage(message);
  else if (host.webkit?.messageHandlers?.external) host.webkit.messageHandlers.external.postMessage(message);
  else window.open(target.href, 'grpvn-signin');
}

export function openEmailDraft(to:string,subject:string,body:string){
 // mailto uses URI encoding, not HTML form encoding: Mail displays '+' literally.
 const target='mailto:'+encodeURIComponent(to)+'?subject='+encodeURIComponent(subject)+'&body='+encodeURIComponent(body.replace(/\r?\n/g,'\r\n'));
 const host=window as NativeWindow;const message=JSON.stringify({Type:'openEmailDraft',URL:target});
 if(host._wails?.invoke)host._wails.invoke(message);
 else if(host.chrome?.webview)host.chrome.webview.postMessage(message);
 else if(host.webkit?.messageHandlers?.external)host.webkit.messageHandlers.external.postMessage(message);
 else window.location.href=target;
}

export type NotificationPermissionState={supported:boolean;granted:boolean;platform?:string;error?:string};
export function isNativeDesktop(){const host=window as NativeWindow;return !!(host._wails?.invoke||host.chrome?.webview?.postMessage||host.webkit?.messageHandlers?.external?.postMessage);}
export function openNotificationSettings(){const host=window as NativeWindow;const message=JSON.stringify({Type:'openNotificationSettings'});if(host._wails?.invoke)host._wails.invoke(message);else if(host.chrome?.webview)host.chrome.webview.postMessage(message);else if(host.webkit?.messageHandlers?.external)host.webkit.messageHandlers.external.postMessage(message);}
export type ChatNotification={id:string;title:string;body:string;target:string;root:string;sound:boolean;action?:'requests';workspace?:string};
function nativeNotification(command:Record<string,unknown>):Promise<NotificationPermissionState>|null{
 const host=window as NativeWindow;
 const send=host._wails?.invoke?host._wails.invoke.bind(host._wails):host.chrome?.webview?.postMessage?host.chrome.webview.postMessage.bind(host.chrome.webview):host.webkit?.messageHandlers?.external?.postMessage?.bind(host.webkit.messageHandlers.external);
 if(!send)return null;
 const requestID=crypto.randomUUID();
 return new Promise((resolve,reject)=>{
  const timer=setTimeout(()=>{window.removeEventListener('grpvn:native-notification',received);reject(Error('The operating system did not respond. Check notification settings.'));},45000);
  const received=(event:Event)=>{const result=(event as CustomEvent).detail;if(result.requestID!==requestID)return;clearTimeout(timer);window.removeEventListener('grpvn:native-notification',received);if(result.error)reject(Error(result.error));else resolve(result);};
  window.addEventListener('grpvn:native-notification',received);send(JSON.stringify({...command,RequestID:requestID}));
 });
}
export async function notificationPermission():Promise<NotificationPermissionState>{
 const native=nativeNotification({Type:'notificationStatus'});if(native)return native;
 return {supported:'Notification' in window,granted:'Notification' in window&&Notification.permission==='granted'};
}
export async function requestNotificationPermission():Promise<NotificationPermissionState>{
 const native=nativeNotification({Type:'requestNotifications'});if(native)return native;
 if(!('Notification' in window))return {supported:false,granted:false};
 return {supported:true,granted:await Notification.requestPermission()==='granted'};
}
export async function sendChatNotification(options:ChatNotification){
 const native=nativeNotification({Type:'notify',ID:options.id,Title:options.title,Body:options.body,Target:options.target,Root:options.root,Sound:options.sound,Action:options.action,Workspace:options.workspace});
 if(native){const result=await native;if(!result.granted)throw Error('Notifications are disabled in system settings.');return;}
 if(!('Notification' in window)||Notification.permission!=='granted')throw Error('Notifications are disabled in browser settings.');
 const notification=new Notification(options.title,{body:options.body,tag:options.id,icon:'/favicon.svg',silent:!options.sound,data:{target:options.target,root:options.root,action:options.action,workspace:options.workspace}});
 notification.onclick=()=>{window.focus();window.dispatchEvent(new CustomEvent('grpvn:open-notification',{detail:notification.data}));notification.close();};
}
export function setUnreadBadge(count:number){
 document.title=(count>0?'('+count+') ':'')+'Grapevine';
 const host=window as NativeWindow;const message=JSON.stringify({Type:'notificationBadge',Count:count});
 if(host._wails?.invoke)host._wails.invoke(message);
 else if(host.chrome?.webview)host.chrome.webview.postMessage(message);
 else if(host.webkit?.messageHandlers?.external)host.webkit.messageHandlers.external.postMessage(message);
 else{const navigatorBadge=navigator as Navigator&{setAppBadge?:(count:number)=>Promise<void>;clearAppBadge?:()=>Promise<void>};void (count?navigatorBadge.setAppBadge?.(count):navigatorBadge.clearAppBadge?.())?.catch(()=>{});}
}

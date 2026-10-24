package server

const page = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>kube-vm-builder</title><link rel="stylesheet" href="/style.css"><script src="/app.js" defer></script></head>
<body><header><h1>kube-vm-builder</h1><p>Docker → ext4 → signed image</p></header><main>
<section><h2>Connection</h2><label>API bearer token <input id="token" type="password" autocomplete="off"></label><p>Token remains in this page's memory. Signing keys never enter the browser.</p></section>
<section><h2>Build image</h2><form id="build">
<label>Docker image tag <input id="tag" required placeholder="ubuntu:24.04"></label>
<label>Artifact name <input id="name" required value="guest.img" pattern="[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}"></label>
<label>Disk size <input id="size" required value="2500M"></label>
<label>Dockerfile (optional; paste or edit)<textarea id="dockerfile" rows="12" spellcheck="false" placeholder="FROM ubuntu:24.04&#10;RUN apt-get update"></textarea></label>
<p>Only this Dockerfile is uploaded. Relative COPY / ADD files are unavailable; no host directory is sent. Leave empty to export an existing daemon-local image.</p>
<label><input id="sign" type="checkbox"> Sign with the daemon's configured key</label><button>Build disk</button></form></section>
<section><h2>Sign existing artifact</h2><form id="sign-form"><label>Owned artifact name <input id="sign-name" required></label><button>Sign image</button></form><p>Only artifacts built in this server session can be signed.</p></section>
<section><h2>Live build logs</h2><button id="cancel" type="button">Cancel operation</button><pre id="logs" role="log" aria-live="polite"></pre><div id="downloads"></div></section>
</main></body></html>`

const style = `:root{color-scheme:dark;font:15px system-ui;background:#0d1117;color:#e6edf3}body{margin:0}header{padding:22px 6%;background:#161b22;border-bottom:1px solid #30363d}h1{margin:0;color:#58a6ff}main{max-width:980px;margin:auto;padding:20px}section{background:#161b22;border:1px solid #30363d;border-radius:8px;padding:20px;margin-bottom:18px}h2{margin-top:0}label{display:block;margin:12px 0}input:not([type=checkbox]),textarea{box-sizing:border-box;width:100%;padding:10px;color:inherit;background:#0d1117;border:1px solid #484f58;border-radius:5px}textarea,pre{font:13px ui-monospace,monospace}button{background:#238636;color:white;border:0;border-radius:5px;padding:10px 16px;cursor:pointer;margin:4px}p{color:#8b949e}pre{white-space:pre-wrap;overflow-wrap:anywhere;max-height:450px;overflow:auto;background:#0d1117;padding:12px}a{color:#58a6ff;margin-right:15px}`

const script = `"use strict";
const el=id=>document.getElementById(id);let active;
function headers(){return {"Authorization":"Bearer "+el("token").value,"Content-Type":"application/json"}}
function append(text){const p=el("logs");const limit=4*1024*1024;p.textContent=(p.textContent+text).slice(-limit);p.scrollTop=p.scrollHeight}
async function download(name){try{const r=await fetch("/api/artifacts/"+encodeURIComponent(name),{headers:headers()});if(!r.ok)throw Error(await r.text());const blob=await r.blob(),url=URL.createObjectURL(blob),a=document.createElement("a");a.href=url;a.download=name;a.click();setTimeout(()=>URL.revokeObjectURL(url),1000)}catch(e){append("\nDownload failed: "+e.message+"\n")}}
function links(event){el("downloads").replaceChildren();for(const suffix of event.signed?["",".manifest",".sig"]:[""]){const b=document.createElement("button");b.textContent="Download "+event.name+suffix;b.onclick=()=>download(event.name+suffix);el("downloads").append(b)}}
async function operate(request){if(active){append("\nAn operation is already running.\n");return}active=new AbortController();el("logs").textContent="";el("downloads").replaceChildren();let terminal=false;
try{const r=await fetch("/api/operate",{method:"POST",headers:headers(),body:JSON.stringify(request),signal:active.signal});if(!r.ok)throw Error(await r.text());
const reader=r.body.getReader(),decoder=new TextDecoder();let pending="";
while(true){const item=await reader.read();pending+=decoder.decode(item.value||new Uint8Array(),{stream:!item.done});let pos;while((pos=pending.indexOf("\n"))>=0){const event=JSON.parse(pending.slice(0,pos));pending=pending.slice(pos+1);if(event.type==="log")append(event.message);else if(event.type==="error"){terminal=true;append("\nERROR: "+event.message+"\n")}else if(event.type==="result"){terminal=true;append("\nComplete: "+event.name+"\n");links(event)}}if(pending.length>65536)throw Error("Invalid event size");if(item.done)break}if(!terminal)throw Error("Stream ended without result");
}catch(e){append("\n"+e.message+"\n")}finally{active=null}}
el("build").onsubmit=e=>{e.preventDefault();operate({action:"build",tag:el("tag").value,name:el("name").value,size:el("size").value,dockerfile:el("dockerfile").value,sign:el("sign").checked})};
el("sign-form").onsubmit=e=>{e.preventDefault();operate({action:"sign",name:el("sign-name").value})};
el("cancel").onclick=()=>{if(active)active.abort()};`

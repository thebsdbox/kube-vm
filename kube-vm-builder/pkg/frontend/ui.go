// Package frontend serves the builder UI without depending on the builder daemon.
package frontend

import (
	"embed"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Keep these copies byte-identical to the repository's /Dockerfiles examples.
// They live in this module so standalone builder builds remain self-contained.
//
//go:embed Dockerfiles/Dockerfile_*
var dockerfiles embed.FS

type dockerfilePreset struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

func presetJSON() string {
	presets := make([]dockerfilePreset, 0, 2)
	entries, err := dockerfiles.ReadDir("Dockerfiles")
	if err != nil {
		panic(err)
	}
	for _, entry := range entries {
		content, err := dockerfiles.ReadFile("Dockerfiles/" + entry.Name())
		if err != nil {
			panic(err)
		}
		presets = append(presets, dockerfilePreset{Name: entry.Name(), Content: string(content)})
	}
	data, err := json.Marshal(presets)
	if err != nil {
		panic(err)
	}
	return string(data)
}

var presets = presetJSON()

// ServeAsset serves a public page or static asset, returning false for other routes.
// Integrated pages use the VM's same-origin API and existing browser credential.
func ServeAsset(w http.ResponseWriter, r *http.Request, integrated bool) bool {
	if r.Method != http.MethodGet {
		return false
	}
	var content, contentType string
	switch r.URL.Path {
	case "/":
		content, contentType = page, "text/html; charset=utf-8"
		if integrated {
			content = strings.Replace(content, `data-integrated="false"`, `data-integrated="true"`, 1)
		}
	case "/app.js":
		content, contentType = script, "text/javascript; charset=utf-8"
	case "/style.css":
		content, contentType = style, "text/css; charset=utf-8"
	case "/dockerfiles.json":
		content, contentType = presets, "application/json; charset=utf-8"
	default:
		return false
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	w.Header().Set("Content-Type", contentType)
	_, _ = io.WriteString(w, content)
	return true
}

const page = `<!doctype html>
<html lang="en" data-integrated="false"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>kube-vm image builder</title><link rel="stylesheet" href="./style.css"><script src="./app.js" defer></script></head>
<body><main class="wrap"><header class="masthead"><div class="brand"><span class="brand-mark" aria-hidden="true">kv</span><div><div class="eyebrow">Image workspace</div><h1>kube-vm-builder</h1><p>Docker → ext4 → signed image</p></div></div><nav class="toolbar"><a id="back" href="/" hidden>Back to VMs</a><button id="theme-toggle" type="button" class="ghost">Appearance</button></nav></header>
<section id="connection"><h2>Connection</h2><label>API bearer token <input id="token" type="password" autocomplete="off"></label><p>Token remains in this page's memory. Signing keys never enter the browser.</p></section>
<p id="vm-auth" role="status" hidden>Using your VM connection token. Signing keys never enter the browser.</p>
<section><h2>Build image</h2><form id="build">
<label>Docker image tag <input id="tag" required placeholder="ubuntu:24.04"></label>
<label>Artifact name <input id="name" required value="guest.img" pattern="[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}"></label>
<label>Disk size <input id="size" required value="2500M"></label>
<label>Dockerfile preset <select id="dockerfile-preset" aria-describedby="preset-status"><option value="">Custom / Existing Docker image</option></select></label>
<p id="preset-status" role="status">Loading Dockerfile presets…</p>
<p>Ubuntu presets include the demo login ubuntu/ubuntu and passwordless sudo: change these before deployment. The Kubernetes preset requires the Ubuntu base image built with tag ubuntu:systemd first.</p>
<label>Dockerfile (optional; paste or edit)<textarea id="dockerfile" rows="12" spellcheck="false" placeholder="FROM ubuntu:24.04&#10;RUN apt-get update"></textarea></label>
<p>Only this Dockerfile is uploaded. Relative COPY / ADD files are unavailable; no host directory is sent. Leave empty to export an existing daemon-local image.</p>
<label><input id="no-cache" type="checkbox"> Build Dockerfile without cache</label>
<label><input id="replace" type="checkbox"> Replace existing disk image and its signing sidecars</label>
<p>Dockerfile builds update the selected Docker tag automatically. To reuse an artifact name, enable disk replacement. The previous disk stays available until the new build succeeds. Stop VMs using that disk before replacing it.</p>
<label><input id="sign" type="checkbox"> Sign with the daemon's configured key</label><button>Build disk</button></form></section>
<section><h2>Sign existing artifact</h2><form id="sign-form"><label>Owned artifact name <input id="sign-name" required></label><button>Sign image</button></form><p>Only artifacts built in this server session can be signed.</p></section>
<section><h2>Live build logs</h2><button id="cancel" type="button">Cancel operation</button><pre id="logs" role="log" aria-live="polite"></pre><div id="downloads"></div></section>
</main></body></html>`

const style = `:root{color-scheme:light;--bg:#f4f6fa;--panel:#ffffff;--ink:#17243b;--muted:#63718a;--accent:#4361d8;--line:#e2e7f0;--shadow:0 4px 20px rgba(23,36,59,.04)}
body.dark{color-scheme:dark;--bg:#10161c;--panel:#17202a;--ink:#e8eef5;--muted:#b0bfce;--accent:#91a5ff;--line:#2a3a49;--shadow:0 16px 30px rgba(0,0,0,.32)}
*{box-sizing:border-box}[hidden]{display:none!important}body{margin:0;min-height:100vh;padding:32px;font:15px/1.6 "Sora",system-ui,sans-serif;color:var(--ink);background:var(--bg)}
.wrap{width:100%;max-width:1440px;margin:auto;display:grid;gap:24px}.masthead,.brand,.toolbar{display:flex;align-items:center;gap:14px}.masthead{justify-content:space-between;flex-wrap:wrap;padding:8px 0 16px}.toolbar{flex-wrap:wrap}.brand-mark{display:grid;place-items:center;width:46px;height:46px;border-radius:14px;background:var(--accent);color:var(--panel);font-weight:700;font-size:1.4rem;letter-spacing:-2px}.eyebrow{color:var(--muted);text-transform:uppercase;letter-spacing:.12em;font-size:.7rem;font-weight:700}
h1{margin:0;font-size:1.65rem;letter-spacing:-.04em}header p{margin:6px 0 0}section{min-width:0;background:var(--panel);border:1px solid var(--line);border-radius:14px;padding:26px;box-shadow:var(--shadow)}h2{margin:0 0 20px;font-size:1rem}form{display:grid;gap:14px;grid-template-columns:repeat(auto-fit,minmax(min(100%,220px),1fr))}label{display:block;font-size:.82rem;font-weight:600;color:var(--muted)}label:has(textarea),form>p{grid-column:1/-1}input:not([type=checkbox]),textarea{display:block;width:100%;margin-top:7px;padding:11px 13px;min-height:44px;color:var(--ink);background:var(--panel);border:1px solid var(--line);border-radius:10px;font:inherit}input[type=checkbox]{accent-color:var(--accent)}textarea{resize:vertical}textarea,pre{font:13px/1.6 "IBM Plex Mono",ui-monospace,monospace}
button{background:#4361d8;color:#fff;border:0;border-radius:10px;padding:10px 16px;min-height:42px;font:600 .85rem "Sora",system-ui,sans-serif;cursor:pointer;align-self:end}button:disabled{opacity:.55;cursor:not-allowed}.ghost{background:var(--bg);color:var(--ink);border:1px solid var(--line)}button:focus-visible,a:focus-visible,input:focus-visible,textarea:focus-visible,select:focus-visible{outline:3px solid var(--accent);outline-offset:3px}p{color:var(--muted);font-size:.85rem}pre{white-space:pre-wrap;overflow-wrap:anywhere;max-height:450px;overflow:auto;background:var(--bg);border:1px solid var(--line);border-radius:10px;padding:14px;min-height:100px}a{color:var(--accent)}#downloads{display:flex;flex-wrap:wrap;gap:10px}select{display:block;width:100%;margin-top:7px;padding:11px 13px;min-height:44px;color:var(--ink);background:var(--panel);border:1px solid var(--line);border-radius:10px;font:inherit}@media(max-width:600px){body{padding:16px}.wrap{gap:18px}section{padding:20px}.toolbar{width:100%}form{grid-template-columns:1fr}}`

const script = `"use strict";
const el=id=>document.getElementById(id);let active;
const integrated=document.documentElement.dataset.integrated==="true";
const api=integrated?"/api/v1/builder/api/":"/api/";
function stored(key){try{return localStorage.getItem(key)||""}catch{return ""}}
function credential(){return integrated?stored("kubevm_web_token").trim():el("token").value.trim()}
function headers(){const token=credential();if(!token)throw Error(integrated?"Open Connection settings in the VM UI and enter your VM token.":"Enter the builder API bearer token.");return {"Authorization":"Bearer "+token,"Content-Type":"application/json"}}
function applyTheme(theme){const dark=theme==="dark";document.body.classList.toggle("dark",dark);el("theme-toggle").textContent=dark?"Light mode":"Dark mode"}
let theme=stored("kubevm_web_theme");if(theme!=="dark"&&theme!=="light")theme=window.matchMedia&&window.matchMedia("(prefers-color-scheme: dark)").matches?"dark":"light";applyTheme(theme);
el("theme-toggle").onclick=()=>{const next=document.body.classList.contains("dark")?"light":"dark";try{localStorage.setItem("kubevm_web_theme",next)}catch{}applyTheme(next)};
function authState(){if(!integrated)return;el("connection").hidden=true;el("back").hidden=false;el("vm-auth").hidden=false;const missing=!credential();el("vm-auth").textContent=missing?"No VM token saved. Return to VMs and open Connection settings to authenticate.":"Using your VM connection token. Signing keys never enter the browser.";for(const button of document.querySelectorAll("form button"))button.disabled=missing}
authState();window.addEventListener("storage",authState);
const dockerfilePresets=new Map();
el("dockerfile-preset").onchange=()=>{const content=dockerfilePresets.get(el("dockerfile-preset").value);if(content!==undefined)el("dockerfile").value=content};
el("dockerfile").oninput=()=>{el("dockerfile-preset").value=""};
async function loadPresets(){try{const response=await fetch("./dockerfiles.json");if(!response.ok)throw Error("Presets unavailable");const presets=await response.json();for(const preset of presets){dockerfilePresets.set(preset.name,preset.content);const option=document.createElement("option");option.value=preset.name;option.textContent=preset.name;el("dockerfile-preset").append(option)}el("preset-status").textContent="Select a preset to populate the editor, then edit as needed."}catch{el("preset-status").textContent="Could not load Dockerfile presets. You can still paste a Dockerfile or use an existing image."}}
loadPresets();
function append(text){const p=el("logs");const limit=4*1024*1024;p.textContent=(p.textContent+text).slice(-limit);p.scrollTop=p.scrollHeight}
async function download(name){try{const r=await fetch(api+"artifacts/"+encodeURIComponent(name),{headers:headers()});if(!r.ok)throw Error(await r.text());const blob=await r.blob(),url=URL.createObjectURL(blob),a=document.createElement("a");a.href=url;a.download=name;a.click();setTimeout(()=>URL.revokeObjectURL(url),1000)}catch(e){append("\nDownload failed: "+e.message+"\n")}}
function links(event){el("downloads").replaceChildren();for(const suffix of event.signed?["",".manifest",".sig"]:[""]){const b=document.createElement("button");b.textContent="Download "+event.name+suffix;b.onclick=()=>download(event.name+suffix);el("downloads").append(b)}}
async function operate(request){if(active){append("\nAn operation is already running.\n");return}active=new AbortController();el("logs").textContent="";el("downloads").replaceChildren();let terminal=false;
try{const r=await fetch(api+"operate",{method:"POST",headers:headers(),body:JSON.stringify(request),signal:active.signal});if(!r.ok)throw Error(await r.text());
const reader=r.body.getReader(),decoder=new TextDecoder();let pending="";
while(true){const item=await reader.read();pending+=decoder.decode(item.value||new Uint8Array(),{stream:!item.done});let pos;while((pos=pending.indexOf("\n"))>=0){const event=JSON.parse(pending.slice(0,pos));pending=pending.slice(pos+1);if(event.type==="log")append(event.message);else if(event.type==="error"){terminal=true;append("\nERROR: "+event.message+"\n")}else if(event.type==="result"){terminal=true;append("\nComplete: "+event.name+"\n");links(event)}}if(pending.length>65536)throw Error("Invalid event size");if(item.done)break}if(!terminal)throw Error("Stream ended without result");
}catch(e){append("\n"+e.message+"\n")}finally{active=null}}
el("build").onsubmit=e=>{e.preventDefault();operate({action:"build",tag:el("tag").value,name:el("name").value,size:el("size").value,dockerfile:el("dockerfile").value,no_cache:el("no-cache").checked,replace:el("replace").checked,sign:el("sign").checked})};
el("sign-form").onsubmit=e=>{e.preventDefault();operate({action:"sign",name:el("sign-name").value})};
el("cancel").onclick=()=>{if(active)active.abort()};`

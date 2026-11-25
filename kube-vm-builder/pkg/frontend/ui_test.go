package frontend

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssets(t *testing.T) {
	for _, integrated := range []bool{false, true} {
		for _, path := range []string{"/", "/app.js", "/style.css", "/dockerfiles.json"} {
			w := httptest.NewRecorder()
			if !ServeAsset(w, httptest.NewRequest("GET", path, nil), integrated) || w.Code != 200 {
				t.Fatalf("asset %s not served", path)
			}
			if w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing security headers")
			}
			if path == "/" && strings.Contains(w.Body.String(), `data-integrated="true"`) != integrated {
				t.Fatal("incorrect page mode")
			}
			if path == "/" && (!strings.Contains(w.Body.String(), `id="replace" type="checkbox"`) ||
				!strings.Contains(w.Body.String(), "Dockerfile builds update the selected Docker tag automatically")) {
				t.Fatal("missing replacement control or Docker tag guidance")
			}
		}
	}
	for _, path := range []string{"/api/operate", "/secrets", "/nested/app.js"} {
		if ServeAsset(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil), false) {
			t.Fatal("served nonasset", path)
		}
	}
	if ServeAsset(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil), false) {
		t.Fatal("accepted non-GET asset")
	}
}

func TestDockerfilePresets(t *testing.T) {
	for _, integrated := range []bool{false, true} {
		w := httptest.NewRecorder()
		ServeAsset(w, httptest.NewRequest("GET", "/dockerfiles.json", nil), integrated)
		if w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatal("incorrect preset content type")
		}
		var got []dockerfilePreset
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		// Presets are byte-identical copies of the repository's /Dockerfiles examples.
		files, err := filepath.Glob("../../../Dockerfiles/*")
		if err != nil {
			t.Fatal(err)
		}
		if len(files) == 0 || len(got) != len(files) {
			t.Fatalf("got %d presets for %d repository examples", len(got), len(files))
		}
		for i, file := range files {
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if name := filepath.Base(file); got[i].Name != name || got[i].Content != string(content) {
				t.Fatalf("incorrect content for %s; update the embedded copy", name)
			}
		}
	}
}

func TestBrowserBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	harness := `
const assert=require("node:assert/strict"),vm=require("node:vm");
const source=SOURCE;
async function check(integrated,presetFailure=false){
 const elements=new Map();
 const element=id=>{if(!elements.has(id))elements.set(id,{value:"",textContent:"",hidden:false,checked:false,children:[],replaceChildren(){this.children=[]},append(b){this.children.push(b)}});return elements.get(id)};
 const storage=new Map([["kubevm_web_token","vm-first"],["kubevm_web_theme","dark"]]),listeners={},requests=[],buttons=[{},{}];
 const presets=[{name:"Dockerfile_ubuntu",content:"FROM ubuntu:noble\nRUN echo '<script>&\"'\n"},{name:"Dockerfile_ubuntu_kubernetes",content:"FROM ubuntu:systemd\n"}];
 let resolvePresets;
 const presetReady=new Promise(resolve=>resolvePresets=resolve);
 let dark=false,clicked=false,fail=false,abort=false;
 const context={console,AbortController,TextDecoder,Uint8Array,setTimeout:fn=>fn(),
  localStorage:{getItem:k=>storage.get(k),setItem:(k,v)=>storage.set(k,v)},
  window:{matchMedia:()=>({matches:false}),addEventListener:(name,fn)=>listeners[name]=fn},
  document:{documentElement:{dataset:{integrated:String(integrated)}},body:{classList:{toggle:(_,v)=>dark=v,contains:()=>dark}},getElementById:element,querySelectorAll:()=>buttons,createElement:()=>({click(){clicked=true}})},
  URL:{createObjectURL:()=>"blob:download",revokeObjectURL:()=>{}},
  fetch:async(path,options)=>{
   if(path==="./dockerfiles.json"){assert.equal(options,undefined);return presetReady}
   requests.push({path,options});
   if(abort)return new Promise((resolve,reject)=>options.signal.addEventListener("abort",()=>reject(Error("Cancelled"))));
   if(fail)return {ok:false,text:async()=>"builder failed"};
   const chunks=['{"type":"log","message":"building\\n"}\n{"type":"res','ult","name":"guest.img","signed":true}\n'];
   return {ok:true,blob:async()=>"image",body:{getReader:()=>({read:async()=>chunks.length?{value:new TextEncoder().encode(chunks.shift()),done:false}:{done:true}})}};
  }
 };
 vm.createContext(context);vm.runInContext(source,context);
 element("dockerfile").value="typed while loading";
 resolvePresets({ok:!presetFailure,json:async()=>presets});
 await new Promise(resolve=>setImmediate(resolve));
 assert.equal(element("dockerfile").value,"typed while loading");
 assert.equal(element("dockerfile-preset").value,"");
 if(presetFailure){
  assert.ok(element("preset-status").textContent.includes("Could not load"));
  assert.equal(element("dockerfile-preset").children.length,0);
 }else{
  assert.equal(element("dockerfile-preset").children.length,2);
  for(const preset of presets){element("dockerfile-preset").value=preset.name;element("dockerfile-preset").onchange();assert.equal(element("dockerfile").value,preset.content)}
  element("dockerfile-preset").value=presets[0].name;element("dockerfile-preset").onchange();
  element("dockerfile").value+="RUN echo edited\n";element("dockerfile").oninput();
  assert.equal(element("dockerfile-preset").value,"");
  element("dockerfile-preset").onchange();assert.equal(element("dockerfile").value,presets[0].content+"RUN echo edited\n");
 }
 assert.equal(dark,true);
 element("theme-toggle").onclick();assert.equal(dark,false);assert.equal(storage.get("kubevm_web_theme"),"light");
 element("token").value="standalone-only";
 if(integrated){assert.equal(element("connection").hidden,true);assert.equal(element("back").hidden,false)}
 const prefix=integrated?"/api/v1/builder/api/":"/api/";
 const auth=integrated?"vm-first":"standalone-only";
 await vm.runInContext('operate({action:"build",name:"guest.img",sign:true})',context);
 assert.equal(requests[0].path,prefix+"operate");
 assert.equal(requests[0].options.headers.Authorization,"Bearer "+auth);
 assert.ok(element("logs").textContent.includes("building\n"));
 assert.ok(element("logs").textContent.includes("Complete: guest.img"));
 assert.equal(element("downloads").children.length,3);
 if(integrated)storage.set("kubevm_web_token","vm-current");
 await element("downloads").children[2].onclick();
 assert.equal(requests[1].path,prefix+"artifacts/guest.img.sig");
 assert.equal(requests[1].options.headers.Authorization,"Bearer "+(integrated?"vm-current":auth));
 assert.equal(clicked,true);
 for(const r of requests)assert.ok(!/[?#]/.test(r.path));
 assert.equal(storage.has("builder_token"),false);
 const edited=element("dockerfile").value;
 element("no-cache").checked=true;
 assert.equal(element("replace").checked,false);
 element("replace").checked=true;
 element("tag").value="custom:tag";element("name").value="edited.img";element("size").value="2500M";
 element("build").onsubmit({preventDefault(){}});
 await new Promise(resolve=>setImmediate(resolve));
 assert.equal(JSON.parse(requests[2].options.body).dockerfile,edited);
 assert.equal(JSON.parse(requests[2].options.body).tag,"custom:tag");
 assert.equal(JSON.parse(requests[2].options.body).no_cache,true);
 assert.equal(JSON.parse(requests[2].options.body).replace,true);
 element("dockerfile").value="";element("dockerfile").oninput();
 assert.equal(element("dockerfile-preset").value,"");
 fail=true;await vm.runInContext('operate({action:"sign",name:"guest.img"})',context);
 assert.equal(JSON.parse(requests[3].options.body).action,"sign");
 assert.ok(element("logs").textContent.includes("builder failed"));
 fail=false;abort=true;const pending=vm.runInContext('operate({action:"build"})',context);element("cancel").onclick();await pending;
 assert.ok(element("logs").textContent.includes("Cancelled"));
 abort=false;element("replace").checked=false;element("build").onsubmit({preventDefault(){}});
 await new Promise(resolve=>setImmediate(resolve));
 assert.equal(JSON.parse(requests.at(-1).options.body).replace,false);
 if(integrated){storage.delete("kubevm_web_token");listeners.storage();assert.ok(buttons.every(b=>b.disabled));const count=requests.length;await vm.runInContext('operate({action:"sign"})',context);assert.equal(requests.length,count);assert.ok(element("logs").textContent.includes("VM token"))}
}
(async()=>{await check(false);await check(true);await check(false,true);await check(true,true)})().catch(e=>{console.error(e);process.exitCode=1});
`
	quoted, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	source := strings.Replace(harness, "SOURCE", string(quoted), 1)
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(source)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser behavior: %v\n%s", err, output)
	}
}

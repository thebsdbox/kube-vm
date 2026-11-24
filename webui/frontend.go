package webui

const frontendHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>kube-vm control</title>
  <link rel="preconnect" href="https://fonts.googleapis.com">
  <link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
  <link href="https://fonts.googleapis.com/css2?family=Sora:wght@400;600;700&family=IBM+Plex+Mono:wght@400;600&display=swap" rel="stylesheet">
  <style>
		html { font-size: 100%; scroll-behavior: smooth; }
    :root {
	--bg: #f4f6fa;
	--panel: #ffffff;
	--sidebar: #edf1f6;
	--ink: #17243b;
	--muted: #63718a;
	--accent: #16835d;
	--accent-2: #657fc4;
      --ok: #176d39;
      --stop: #9a2f2f;
	--line: #e2e7f0;
	--shadow: 0 4px 20px rgba(23, 36, 59, 0.04);
    }
		body.dark {
			--bg: #071012;
			--panel: #0a1315;
			--sidebar: #081113;
			--ink: #e2e8e7;
			--muted: #929fa0;
			--accent: #47d9a6;
			--accent-2: #8799ef;
			--ok: #47d9a6;
			--stop: #f18484;
			--line: #273336;
			--shadow: none;
		}
    * { box-sizing: border-box; }
    body {
      margin: 0;
      min-height: 100vh;
      font-family: "Sora", sans-serif;
      color: var(--ink);
			background: var(--bg);
			padding: 0;
			line-height: 1.6;
      animation: reveal 280ms ease-out;
    }
		body.dark {
			background: var(--bg);
		}
    @keyframes reveal { from { opacity: 0; transform: translateY(6px); } to { opacity: 1; transform: translateY(0); } }
	.wrap { width: 100%; max-width: none; margin: 0 auto; display: grid; grid-template-columns: 252px minmax(0, 1fr); gap: 0 28px; padding: 0 28px 48px 0; }
	.sidebar { grid-column: 1; grid-row: 1 / span 20; position: sticky; top: 0; align-self: start; height: 100vh; display: flex; flex-direction: column; padding: 24px 12px; background: var(--sidebar); border-right: 1px solid var(--line); overflow-y: auto; }
	.sidebar-brand { display: flex; align-items: center; gap: 12px; padding: 6px 12px 24px; border-bottom: 1px solid var(--line); font-weight: 600; }
	.sidebar-group { padding: 26px 12px 8px; color: var(--muted); font: 0.72rem "IBM Plex Mono", monospace; letter-spacing: 0.09em; text-transform: uppercase; }
	.sidebar nav { display: grid; gap: 4px; flex-shrink: 0; }
	.sidebar nav button, .sidebar nav summary { width: 100%; min-height: 36px; padding: 8px 12px; text-align: left; background: transparent; color: var(--muted); font: 400 0.85rem "Sora", sans-serif; border-radius: 10px; cursor: pointer; }
	.sidebar nav button:hover, .sidebar nav summary:hover, .sidebar nav .active { background: color-mix(in srgb, var(--accent) 12%, transparent); color: var(--accent); transform: none; }
	.sidebar nav .active { font-weight: 600; }
	.sidebar nav [aria-hidden="true"] { display: inline-block; width: 26px; font-family: "IBM Plex Mono", monospace; }
	.sidebar-brand, .sidebar-group, .sidebar-footer { flex-shrink: 0; }
	.instance-branch { min-width: 0; }
	.instance-branch > summary { display: flex; align-items: center; list-style: none; }
	.instance-branch > summary::-webkit-details-marker { display: none; }
	.instance-branch > summary::after { content: '+'; margin-left: auto; }
	.instance-branch[open] > summary::after { content: '-'; }
	.instance-tree { list-style: none; margin: 4px 8px 8px 24px; padding: 0 0 0 10px; border-left: 1px solid var(--line); }
	.instance-tree li { position: relative; min-width: 0; }
	.instance-tree li::before { content: ''; position: absolute; top: 18px; left: -10px; width: 10px; border-top: 1px solid var(--line); }
	.sidebar nav .instance-link { display: flex; align-items: center; gap: 8px; padding: 8px; font-size: 0.75rem; }
	.instance-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; }
	.instance-link .state { flex-shrink: 0; font-size: 0.6rem; padding: 2px 4px; border-radius: 3px; }
	.instance-empty { padding: 8px; color: var(--muted); font-size: 0.75rem; }
	[hidden] { display: none !important; }
	.instance-back { margin-bottom: 12px; }
	.instance-configuration { margin: 0; }
	.instance-configuration dt { color: var(--muted); font-size: 0.8rem; }
	.instance-configuration dd { margin: 6px 0 0; overflow-wrap: anywhere; white-space: pre-wrap; font-size: 0.85rem; }
	.instance-view .vm-grid { grid-template-columns: minmax(0, 1fr); }
	.instance-view #machines-panel { border: 0; background: transparent; overflow: visible; }
	.instance-view #machines-panel > .content { padding: 0; }
	.instance-resources { display: flex; flex-wrap: wrap; gap: 20px 40px; margin: 0; }
	.instance-resources dt { color: var(--muted); font-size: 0.8rem; }
	.instance-resources dd { margin: 4px 0 0; font: 600 1rem "IBM Plex Mono", monospace; }
	.instance-details > label { display: flex; align-items: center; gap: 8px; margin-top: 16px; }
	.switch-layout { display: grid; grid-template-columns: minmax(0, 1fr); gap: 24px; align-items: start; }
	.switch-diagram { width: 100%; height: 360px; position: relative; perspective: 1600px; overflow: hidden; }
	.switch-model { --switch-depth: 200px; width: calc(100% - 160px); max-width: 920px; height: 180px; margin: 0 auto; position: relative; top: 110px; transform-style: preserve-3d; transform: rotateX(-20deg) rotateY(-24deg); }
	.switch-chassis { position: absolute; border: 2px solid #505653; backface-visibility: hidden; }
	.switch-top { width: 100%; height: var(--switch-depth); top: calc(var(--switch-depth) / -2); background: linear-gradient(125deg, #393d3b, #151917); transform: rotateX(90deg); }
	.switch-top::after { content: "kube-vm / network fabric"; position: absolute; left: 28px; top: 28px; color: #6b756f; font: 12px "IBM Plex Mono", monospace; letter-spacing: 0.12em; }
	.switch-side { width: var(--switch-depth); height: 100%; left: calc(100% - var(--switch-depth) / 2); background: #111512; transform: rotateY(90deg); }
	.switch-side::after { content: ""; position: absolute; inset: 16px 10px; background: repeating-linear-gradient(to bottom, #030604 0 5px, #404842 5px 8px, #151a16 8px 12px); border: 4px solid #060a07; }
	.switch-front { width: 100%; height: 100%; padding: 12px; background: linear-gradient(110deg, #07320d, #0d2112); border-color: #398643; box-shadow: inset 0 0 0 4px #102f16, 0 8px 18px #0006; transform: translateZ(calc(var(--switch-depth) / 2)); color: #c1e9c6; }
	.switch-label { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-bottom: 10px; font: 12px "IBM Plex Mono", monospace; }
	.switch-port-count { color: #79be83; font-size: 10px; }
	.switch-front-content { display: grid; grid-template-columns: 64px minmax(0, 1fr); gap: 12px; }
	.switch-status-lights { border-right: 1px solid #2b5c34; padding-right: 12px; }
	.switch-power { display: block; width: 24px; height: 24px; margin: 0 auto 12px; background: #69ff4c; border: 5px solid #134a1c; box-shadow: 0 0 12px #69ff4c66; }
	.switch-led-grid { display: grid; grid-template-columns: repeat(4, 1fr); gap: 4px; }
	.switch-led { height: 5px; background: #24562c; }
	.switch-led.connected { background: #69ff4c; box-shadow: 0 0 5px #69ff4c88; }
	.switch-led.pending { background: #f5ba61; }
	.switch-port-banks { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; max-height: 128px; overflow-y: auto; padding: 3px; }
	.switch-bank { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 6px; align-content: start; background: #051d09; border: 2px solid #20642c; padding: 5px; }
	.switch-port { min-width: 0; min-height: 0; padding: 0; border: 0; border-radius: 0; background: transparent; color: #95c19b; cursor: pointer; font: 9px "IBM Plex Mono", monospace; }
	.switch-jack { display: block; height: 28px; background: #184e23; border: 3px solid #0a3012; box-shadow: inset 0 0 0 2px #367a40; clip-path: polygon(0 0, 100% 0, 100% 80%, 75% 80%, 75% 100%, 25% 100%, 25% 80%, 0 80%); position: relative; }
	.switch-jack::after { content: ""; position: absolute; inset: 3px 3px 9px; border-top: 3px dotted #589463; }
	.switch-port.connected .switch-jack { background: #69ff4c; box-shadow: inset 0 0 0 2px #b3ff9c; }
	.switch-port.pending .switch-jack { background: #f5ba61; }
	.switch-port:hover, .switch-port:focus-visible, .switch-port.selected { color: #e3ffe3; outline: 2px solid #a7ff95; outline-offset: 2px; }
	.switch-port-number { display: block; margin-top: 3px; }
	@media (max-width: 700px) {
		.switch-model { --switch-depth: 100px; width: calc(100% - 64px); top: 100px; transform: rotateX(-16deg) rotateY(-14deg); }
		.switch-front-content { grid-template-columns: 32px minmax(0, 1fr); gap: 8px; }
		.switch-status-lights { padding-right: 6px; }
		.switch-led-grid { gap: 2px; }
		.switch-power { width: 18px; height: 18px; border-width: 3px; }
		.switch-port-banks { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 6px; }
		.switch-bank { gap: 4px; padding: 4px; }
		.switch-label { font-size: 10px; }
		.switch-port-count { font-size: 8px; }
	}
	.switch-details-scroll { overflow-x: auto; }
	.switch-details { width: 100%; margin: 0; }
	.switch-details th { color: var(--muted); font-size: 0.75rem; white-space: nowrap; }
	.switch-details td { font-family: "IBM Plex Mono", monospace; font-size: 0.8rem; overflow-wrap: anywhere; min-width: 100px; }
	.switch-connect { margin-top: 24px; display: flex; gap: 12px; align-items: end; flex-wrap: wrap; }
	.switch-connect .field { flex: 1 1 260px; }
	.automation-map { display: grid; gap: 14px; margin: 18px 0 24px; }
	.automation-map-group { min-width: 0; padding: 14px; border: 1px solid var(--line); border-radius: 8px; background: var(--bg); }
	.automation-map-group h4 { margin: 0 0 12px; font-size: 0.95rem; }
	.automation-map-nodes { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 240px), 1fr)); gap: 10px; }
	.automation-map-vm { min-width: 0; padding: 10px; border: 1px solid var(--line); border-radius: 6px; background: var(--panel); }
	.automation-map-vm-link, .automation-map-command { width: 100%; min-width: 0; text-align: left; }
	.automation-map-vm-link { padding: 6px 8px; background: color-mix(in srgb, var(--accent) 10%, transparent); color: var(--ink); }
	.automation-map-commands { display: grid; gap: 6px; margin-top: 8px; }
	.automation-map-command { display: flex; align-items: baseline; gap: 8px; overflow: hidden; padding: 6px 8px; background: transparent; color: var(--muted); font: 0.78rem "IBM Plex Mono", monospace; }
	.automation-map-command-icon { flex: 0 0 auto; color: var(--accent); }
	.automation-map-command-text { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
	.instance-view .toolbar [data-reveal], .instance-view #open-builder { display: none; }
	.masthead .brand { min-width: 0; max-width: 100%; }
	.brand > div { min-width: 0; }
	.brand-mark { flex-shrink: 0; }
	.title { overflow-wrap: anywhere; }
	.sidebar-footer { margin-top: auto; padding: 14px 12px 0; border-top: 1px solid var(--line); color: var(--muted); font: 0.76rem "IBM Plex Mono", monospace; }
	.wrap > header, .wrap > .panel { grid-column: 2; min-width: 0; }
	.wrap > .panel { margin-top: 20px; }
	.wrap.automation-view > :not(.sidebar):not(#automation-panel) { display: none; }
    .title { margin: 0; font-size: clamp(1.4rem, 2.8vw, 2.2rem); letter-spacing: 0.01em; }
    .subtitle { margin: 6px 0 0; color: var(--muted); font-size: 0.95rem; }
    .cards { display: grid; gap: 12px; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); }
    .card, .panel { background: var(--panel); border: 1px solid var(--line); border-radius: 14px; box-shadow: var(--shadow); }
    .card { padding: 12px 14px; }
    .k { color: var(--muted); font-size: 0.8rem; margin-bottom: 4px; }
    .v { font-size: 1.05rem; font-weight: 700; font-family: "IBM Plex Mono", monospace; }
    .panel { overflow: hidden; }
    .panel h2 { margin: 0; padding: 12px 14px; border-bottom: 1px solid var(--line); font-size: 1rem; }
	.panel-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; padding: 12px 14px; border-bottom: 1px solid var(--line); }
	.panel-head h2 { padding: 0; border-bottom: 0; }
	.panel-head { flex-wrap: wrap; }
	.stats-history { margin-top: 16px; border-top: 1px solid var(--line); padding-top: 14px; }
	.stats-history[hidden] { display: none; }
	.history-controls { display: grid; gap: 10px; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); }
	.history-chart { margin-top: 12px; border: 1px solid var(--line); border-radius: 6px; background: var(--panel); overflow: hidden; }
	.history-chart svg { display: block; width: 100%; height: auto; min-height: 180px; }
	.history-chart text { fill: var(--muted); font: 12px "IBM Plex Mono", monospace; }
	.history-chart .chart-grid { stroke: var(--line); stroke-width: 1; }
	.history-chart .chart-area { fill: var(--series-color); fill-opacity: 0.12; stroke: none; }
	.history-chart .chart-series { fill: none; stroke-width: 1.5; stroke-linecap: round; stroke-linejoin: round; }
	.history-legend { display: flex; flex-wrap: wrap; gap: 16px; margin-top: 10px; font-size: 0.85rem; }
	.history-key::before { content: ''; display: inline-block; width: 12px; height: 12px; margin-right: 7px; vertical-align: middle; border: 1px solid var(--series-color); background: color-mix(in srgb, var(--series-color) 20%, transparent); }
    .content { padding: 14px; }
    .grid { display: grid; gap: 10px; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); }
    .compact-grid { grid-template-columns: repeat(auto-fit, minmax(140px, 1fr)); gap: 8px; }
    .field { display: flex; flex-direction: column; gap: 4px; min-width: 0; }
    label { display: block; font-size: 0.82rem; color: var(--muted); margin-bottom: 4px; }
	input, textarea, select { width: 100%; font: inherit; border: 1px solid var(--line); border-radius: 10px; padding: 9px 10px; background: #fff; }
    .compact-grid input, .compact-grid textarea { padding: 7px 8px; }
	.compact-grid select { padding: 7px 8px; }
	.base-disk-field { grid-column: span 2; min-width: min(100%, 20rem); }
	.base-disk-field select { min-width: 0; }
    textarea { min-height: 72px; resize: vertical; }
    .advanced-wrap { margin-top: 12px; }
    .advanced-toggle { display: inline-flex; align-items: center; gap: 6px; }
    .advanced { display: none; margin-top: 10px; }
    .advanced.open { display: block; }
    .actions { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 10px; }
    button { border: 0; border-radius: 10px; padding: 9px 13px; font: 600 0.92rem "Sora", sans-serif; cursor: pointer; transition: transform 120ms ease, opacity 120ms ease; }
    button:hover { transform: translateY(-1px); }
    .primary { background: var(--accent); color: #fff; }
	.toggle-on { background: var(--accent); color: #fff; }
	.toggle-off { background: #ece2d2; color: #263428; }
    .warn { background: var(--accent-2); color: #fff; }
    .ghost { background: #ece2d2; color: #263428; }
    .status { min-height: 1.2em; color: var(--muted); font-size: 0.9rem; margin-top: 8px; }
    table { width: 100%; border-collapse: collapse; font-size: 0.9rem; }
    th, td { text-align: left; padding: 10px; border-bottom: 1px solid var(--line); vertical-align: top; }
    th { color: var(--muted); font-weight: 600; }
    .mono { font-family: "IBM Plex Mono", monospace; }
    .state { display: inline-block; padding: 2px 8px; border-radius: 999px; font-size: 0.78rem; font-weight: 700; letter-spacing: 0.02em; text-transform: uppercase; }
    .running { background: #ddf1e2; color: var(--ok); }
    .idle { background: #dceef8; color: #155878; }
    .paused { background: #fff0cc; color: #805600; }
    .stopped { background: #f8e1e1; color: var(--stop); }
	body.dark .running { background: #183528; }
	body.dark .paused { background: #3d3218; color: #ffd580; }
	body.dark .stopped { background: #3d1d21; }
	.console { width: 100%; min-height: 260px; background: #101410; border-radius: 10px; border: 1px solid #2a352a; padding: 8px; overflow: hidden; }
	.console-shell { width: 100%; height: 300px; }
	.console-fallback { width: 100%; height: 300px; overflow: auto; white-space: pre-wrap; color: #ccf6cc; font: 400 0.83rem "IBM Plex Mono", monospace; padding: 6px; }
		.two { display: grid; gap: 14px; grid-template-columns: 1fr; }
		.head-row { display: flex; justify-content: space-between; align-items: center; gap: 10px; }
		@media (max-width: 920px) { .two { grid-template-columns: 1fr; } }
	.masthead { display: flex; justify-content: space-between; align-items: center; gap: 20px; flex-wrap: wrap; padding: 8px 0 16px; }
	.brand { display: flex; align-items: center; gap: 14px; }
	.brand-mark { display: grid; place-items: center; width: 46px; height: 46px; border-radius: 14px; background: var(--accent); color: var(--panel); font-weight: 700; letter-spacing: -2px; font-size: 1.4rem; }
	.eyebrow { color: var(--muted); text-transform: uppercase; letter-spacing: 0.12em; font-size: 0.7rem; font-weight: 700; }
	.title { font-size: 1.65rem; letter-spacing: -0.04em; }
	.subtitle { font-size: 0.9rem; }
	.toolbar { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
	.panel { border-radius: 18px; scroll-margin-top: 24px; }
	.panel-head, .panel h2 { padding: 22px 26px; }
	.panel-head h2 { padding: 0; }
	.section-note { margin: 4px 0 0; color: var(--muted); font-size: 0.85rem; }
	.content { padding: 26px; }
	.panel > summary { list-style: none; cursor: pointer; padding: 22px 26px; display: flex; align-items: center; gap: 16px; }
	.panel > summary::-webkit-details-marker { display: none; }
	.panel > summary::after { content: '+'; margin-left: auto; color: var(--muted); font-size: 1.35rem; }
	.panel[open] > summary { border-bottom: 1px solid var(--line); }
	.panel[open] > summary::after { content: '−'; }
	.panel > summary strong { display: block; font-size: 1rem; }
	.panel > summary small { display: block; color: var(--muted); font-size: 0.85rem; margin-top: 3px; }
	.grid, .compact-grid { gap: 20px; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); }
	.compact-grid input, .compact-grid textarea, .compact-grid select, input, textarea, select { padding: 11px 13px; min-height: 44px; color: var(--ink); background: var(--panel); border-radius: 10px; }
	label { font-size: 0.82rem; font-weight: 600; margin-bottom: 7px; }
	input:disabled { opacity: 0.55; }
	input[type="checkbox"] { min-height: 18px; height: 18px; width: 18px; padding: 0; accent-color: var(--accent); }
	button { min-height: 42px; font-size: 0.85rem; padding: 10px 16px; }
	button:focus-visible, summary:focus-visible, a:focus-visible, input:focus-visible, select:focus-visible, textarea:focus-visible, .vm-card:focus-visible, .instance-details:focus-visible { outline: 3px solid var(--accent); outline-offset: 3px; }
	.primary, .toggle-on { color: var(--panel); background: var(--accent); }
	.ghost, .toggle-off { color: var(--ink); background: var(--bg); border: 1px solid var(--line); }
	.danger { color: var(--stop); background: transparent; border: 1px solid var(--line); }
	.actions { gap: 10px; margin-top: 20px; }
	.status { font-size: 0.85rem; overflow-wrap: anywhere; }
	.status:empty { display: none; }
	.fleet-summary { color: var(--muted); font-size: 0.85rem; }
	.vm-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 340px), 1fr)); gap: 20px; }
	.vm-card { border: 1px solid var(--line); border-radius: 14px; padding: 22px; min-width: 0; background: var(--panel); }
	.vm-card h3 { margin: 0; font-size: 1.05rem; overflow-wrap: anywhere; }
	.vm-card .card-heading { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
	.vm-resources { display: flex; gap: 16px; flex-wrap: wrap; color: var(--muted); font-size: 0.85rem; margin: 18px 0; }
	.vm-network { font-size: 0.82rem; color: var(--muted); overflow-wrap: anywhere; }
	.vm-traffic { margin-top: 12px; color: var(--muted); font-size: 0.78rem; overflow-wrap: anywhere; }
	.traffic-link { display: block; min-height: 0; padding: 5px 0; background: transparent; color: var(--accent); text-align: left; font-size: 0.78rem; }
	.vm-more { margin-top: 18px; border-top: 1px solid var(--line); padding-top: 14px; }
	.vm-more > summary { cursor: pointer; color: var(--muted); font-size: 0.85rem; }
	.vm-more dl { font-size: 0.8rem; }
	.vm-more dt { color: var(--muted); margin-top: 12px; }
	.vm-more dd { margin: 3px 0 0; overflow-wrap: anywhere; }
	.empty-state { padding: 40px 24px; text-align: center; color: var(--muted); grid-column: 1 / -1; }
	.empty-state strong { display: block; color: var(--ink); font-size: 1.1rem; margin-bottom: 8px; }
	.stats-toolbar { margin: 26px 0 14px; display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px; }
	.metrics-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 280px), 1fr)); gap: 20px; }
	.metric-section { padding: 20px; border: 1px solid var(--line); border-radius: 12px; overflow-wrap: anywhere; }
	.metric-section h3 { margin: 0 0 12px; font-size: 0.95rem; }
	.metric-section p { color: var(--muted); font-size: 0.85rem; }
	.console-shell { height: 400px; }
	.two { grid-template-columns: minmax(0, 1fr) 290px; gap: 28px; }
	.console-tools .actions button { flex: 1 1 auto; }
	.config-tools { display: flex; align-items: end; gap: 14px; flex-wrap: wrap; margin-bottom: 20px; }
	.config-tools .field { flex: 1 1 240px; }
	.config-tools .actions { margin: 0; }
	.nic-rows { display: grid; gap: 12px; margin-top: 10px; }
	.nic-row { border: 1px solid var(--line); border-radius: 10px; padding: 12px; }
	.nic-row .nic-controls { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)) auto; align-items: end; gap: 12px; }
	.nic-row .nic-controls label { min-width: 0; margin: 0; }
	.nic-mac-controls { display: flex; align-items: end; gap: 6px; min-width: 0; }
	.nic-mac-controls label { flex: 1; min-width: 0; }
	.nic-mac-controls input { min-width: 0; }
	.nic-mac-controls button { padding: 9px 10px; white-space: nowrap; }
	.nic-row .nic-switch { grid-column: 1 / -2; display: flex; align-items: center; gap: 8px; }
	@media (max-width: 960px) { .two { grid-template-columns: 1fr; } .console-tools { max-width: none; } }
	@media (max-width: 800px) { .wrap { display: block; padding: 0 16px 32px; } .sidebar { position: static; height: auto; margin: 0 -16px 20px; padding: 12px 16px; border-right: 0; border-bottom: 1px solid var(--line); } .sidebar-brand { padding: 4px 8px 12px; } .sidebar-group, .sidebar-footer { display: none; } .sidebar nav { display: flex; align-items: start; overflow-x: auto; gap: 4px; } .sidebar nav button { white-space: nowrap; width: auto; } .instance-branch { flex: 0 0 230px; } .sidebar nav .instance-link { width: 100%; } .wrap > .panel { margin-top: 18px; } }
	@media (max-width: 600px) { .content, .panel-head, .panel h2, .panel > summary { padding: 20px; } .panel-head h2 { padding: 0; } .base-disk-field { grid-column: span 1; min-width: 0; } .masthead .toolbar { width: 100%; } .grid, .compact-grid { grid-template-columns: 1fr; } .nic-row .nic-controls { grid-template-columns: minmax(0, 1fr) auto; } .nic-row .nic-controls label:first-child, .nic-row .nic-mac-controls { grid-column: 1 / -1; } .vm-card { padding: 18px; } }
	.masthead { padding: 22px 0; border-bottom: 1px solid var(--line); }
	.brand-mark { border-radius: 4px; background: color-mix(in srgb, var(--accent) 16%, transparent); color: var(--accent); }
	.panel, .card, .vm-card, .metric-section { border-radius: 6px; }
	.panel { box-shadow: none; }
	.panel-head h2, .panel > summary strong { color: var(--accent); }
	.panel-head h2 { font-size: 1.5rem; }
	.k, .sidebar-group, .history-controls label { font-family: "IBM Plex Mono", monospace; text-transform: uppercase; letter-spacing: 0.04em; }
	.vm-card .state { border-radius: 3px; font-family: "IBM Plex Mono", monospace; }
	.stats-history { border-top: 1px solid var(--line); padding-top: 22px; }
	.history-controls { align-items: end; }
	.history-legend { font-family: "IBM Plex Mono", monospace; text-transform: uppercase; color: var(--muted); }
	body.dark .running { background: #10362d; }
	body.dark .idle { background: #183544; color: #9cdbff; }
	body.dark .paused { background: #3d3218; }
	body.dark .stopped { background: #302326; }
	@media (prefers-reduced-motion: reduce) { html { scroll-behavior: auto; } body { animation: none; } button { transition: none; } }
  </style>
</head>
<body>
  <main class="wrap">
		<aside class="sidebar" aria-label="Workspace navigation">
			<div class="sidebar-brand"><span class="brand-mark" aria-hidden="true">kv</span><span>kube-vm</span></div>
			<div class="sidebar-group">Workspace</div>
			<nav aria-label="Workspace">
				<details class="instance-branch" open>
					<summary class="active" id="instances-nav" data-reveal="machines-panel" aria-current="true"><span aria-hidden="true">&#9635;</span>Instances</summary>
					<ul class="instance-tree" id="instance-tree" aria-label="Instances"><li class="instance-empty">Loading instances...</li></ul>
				</details>
				<button type="button" data-reveal="launch-panel"><span aria-hidden="true">+</span>New instance</button>
				<button type="button" data-reveal="automation-panel"><span aria-hidden="true">&gt;_</span>Automation</button>
				<button type="button" data-reveal="statistics-panel"><span aria-hidden="true">&#9685;</span>Utilization</button>
				<button type="button" data-reveal="console-panel"><span aria-hidden="true">&gt;_</span>Console</button>
				<button type="button" data-reveal="port-panel"><span aria-hidden="true">&#8599;</span>Guest web port</button>
			</nav>
			<div class="sidebar-group">Manage</div>
			<nav aria-label="Manage">
				<button type="button" data-reveal="switch-panel"><span aria-hidden="true">&#8644;</span>Switch</button>
				<button type="button" data-reveal="memory-keys-panel"><span aria-hidden="true">&#9919;</span>Memory encryption</button>
				<button type="button" data-reveal="saved-configurations"><span aria-hidden="true">&#9636;</span>Configurations</button>
				<button type="button" data-reveal="connection-settings"><span aria-hidden="true">&#9881;</span>Connection</button>
			</nav>
			<div class="sidebar-footer">Virtual machine workspace</div>
		</aside>
		<header>
			<div class="masthead">
				<div class="brand"><span class="brand-mark" aria-hidden="true">kv</span><div><div class="eyebrow" id="workspace-eyebrow">Virtual machine workspace</div><h1 class="title" id="workspace-title">kube-vm</h1></div></div>
				<div class="toolbar">
					<button class="ghost" type="button" data-reveal="statistics-panel">Statistics</button>
					<button class="ghost" type="button" data-reveal="connection-settings">Connection</button>
					<button class="ghost" id="open-builder" type="button" disabled title="Configure the builder integration and enter your VM token in Connection settings.">Image builder</button>
					<button class="ghost" id="theme-toggle" type="button">Appearance</button>
					<button class="primary" type="button" data-reveal="launch-panel">+ New VM</button>
				</div>
				<button class="ghost instance-back" id="all-instances" type="button" hidden>Back to all instances</button>
			</div>
			<div class="fleet-summary" id="fleet-summary">Connecting to your workspace…</div>
			<div class="status" id="status" role="status" aria-live="polite"></div>
		</header>

		<section class="panel" id="machines-panel" aria-labelledby="machines-heading">
			<div class="panel-head" id="machines-panel-head"><div><h2 id="machines-heading">Virtual machines</h2><p class="section-note" id="machines-description">Your machines, without the noise. Open a console or explore details when you need them.</p></div><button class="ghost" type="button" id="refresh">Refresh</button></div>
			<div class="content"><div class="vm-grid" id="vm-rows"><div class="empty-state">Loading virtual machines…</div></div></div>
		</section>

		<section class="panel" id="instance-configuration-panel" aria-labelledby="instance-configuration-heading" hidden>
			<div class="panel-head"><div><h2 id="instance-configuration-heading">Configuration</h2><p class="section-note">Current instance configuration, reported by the daemon. Read-only.</p></div></div>
			<div class="content"><dl class="grid instance-configuration" id="instance-configuration"></dl></div>
		</section>

		<details class="panel" id="console-panel" open>
			<summary><div><strong>Console</strong><small id="console-description">Connect to a machine or share a dedicated terminal window. Collapse without disconnecting.</small></div></summary>
			<div class="content two">
				<div>
					<div class="console"><div class="console-shell" id="console-terminal"></div></div>
					<div class="status" id="console-hint">Click terminal to focus. Paste with Ctrl+Shift+V or Cmd+V. Ctrl+L clears local terminal view.</div>
				</div>
				<div class="console-tools">
					<label for="console-uid">Machine ID</label><input id="console-uid" placeholder="Select Console on a VM above" />
					<div class="actions"><button class="primary" id="console-open" type="button">Open Console</button><button class="ghost" id="console-open-window" type="button">Open Shared Window</button><button class="ghost" id="console-copy-link" type="button">Copy Share Link</button><button class="ghost" id="console-close" type="button">Close</button></div>
					<div style="margin-top:10px;">
						<label for="console-share-mode">Shared window mode</label>
						<select id="console-share-mode">
							<option value="rw">Read-write</option>
							<option value="ro">Read-only</option>
						</select>
					</div>
					<div id="console-fallback-controls" style="display:none; margin-top:8px;">
						<label>Fallback input</label>
						<textarea id="console-fallback-input" placeholder="Type input for guest console"></textarea>
						<div class="actions"><button class="warn" id="console-fallback-send" type="button">Send Input</button></div>
					</div>
					<div class="status" id="console-status"></div>
				</div>
			</div>
		</details>

		<details class="panel" id="port-panel">
			<summary><div><strong>Guest web port</strong><small>Browse an HTTP service on a running NAT VM (session expires after 15 minutes).</small></div></summary>
			<div class="content">
				<div class="actions">
					<label for="port-uid">Machine ID</label><input id="port-uid" placeholder="Select a VM" />
					<label for="port-number">TCP port</label><input id="port-number" type="number" min="1" max="65535" value="80" />
					<button class="primary" type="button" id="port-open">Connect</button>
					<button class="ghost" type="button" id="port-close">Disconnect</button>
				</div>
				<div class="status" id="port-status" role="status"></div>
				<iframe id="port-frame" title="Guest web service" sandbox="allow-scripts allow-forms" referrerpolicy="no-referrer" style="width:100%;height:600px;border:1px solid var(--line);border-radius:10px;" hidden></iframe>
			</div>
		</details>

		<details class="panel" id="statistics-panel">
			<summary><div><strong id="statistics-heading">Statistics explorer</strong><small id="statistics-description">Server health, VM resources, network traffic, storage I/O, and historical graphs</small></div></summary>
			<div class="content">
				<section class="cards" id="cards"></section>
				<div class="stats-toolbar"><div class="field"><label for="statistics-vm">Inspect a virtual machine</label><select id="statistics-vm"><option value="">Select a VM for detailed statistics</option></select></div><button id="stats-history-toggle" class="toggle-off" type="button" aria-controls="stats-history" aria-expanded="false">Show History</button></div>
				<div class="metrics-grid" id="vm-statistics"><p class="section-note">Choose a VM to explore CPU, memory, network, and disk activity.</p></div>
				<div class="stats-history" id="stats-history" hidden>
					<div class="history-controls">
						<div><label for="stats-history-source">Source</label><select id="stats-history-source"><option value="all">Server / all VMs</option></select></div>
						<div><label for="stats-history-metric">Metric</label><select id="stats-history-metric">
							<option value="throughput">Storage throughput</option>
							<option value="iops">Storage IOPS</option>
							<option value="latency">Storage average latency</option>
							<option value="pending">Storage pending requests</option>
							<option value="errors">Storage errors / second</option>
							<option value="network">Network throughput</option>
							<option value="packets">Network packet rate</option>
							<option value="cpu">Host CPU</option>
							<option value="memory">Memory</option>
						</select></div>
						<div><label for="stats-history-window">Time window</label><select id="stats-history-window">
							<option value="5">Last 5 minutes</option><option value="15" selected>Last 15 minutes</option><option value="60">Last hour</option>
						</select></div>
					</div>
					<div class="history-chart" id="stats-history-chart"></div>
					<div class="history-legend" id="stats-history-legend"></div>
					<div class="status" id="stats-history-summary"></div>
					<div class="status">Samples are collected every 5 seconds while this page is open, even when hidden. Up to one hour is kept in this tab; reloading clears history. Memory shows daemon RSS or VM assigned memory.</div>
					<div class="status">Network RX/TX follows the host-side NIC counters: RX is traffic delivered to the guest, TX is traffic sent by the guest. Choose a VM or network interface for network graphs; disk sources have no network metrics.</div>
				</div>
			</div>
		</details>

		<details class="panel" id="launch-panel">
			<summary><div><strong>Create a virtual machine</strong><small>Choose a kernel, allocate resources, and launch a new instance</small></div></summary>
      <div class="content">
        <form id="start-form">
          <div class="grid compact-grid">
						<div class="field"><label for="start-uid">Machine ID</label><input id="start-uid" name="uid" placeholder="Automatically generated" /></div>
						<div class="field"><label for="start-memory">Memory (MiB)</label><input id="start-memory" name="mem" type="number" min="1" value="1024" /></div>
						<div class="field"><label for="start-memory-balancing">Automatic memory balancing (opt in)</label><input id="start-memory-balancing" name="memory_balancing" type="checkbox" style="width:auto;" /><small class="section-note">Requires the guest virtio_balloon driver. Redistributes spare RAM asynchronously; overcommit is not guaranteed.</small></div>
						<div class="field"><label for="start-memory-min">Minimum memory (MiB)</label><input id="start-memory-min" name="memory_min" type="number" min="1" step="1" placeholder="Half of configured memory" /><small class="section-note">Only with balancing enabled; a positive floor no greater than configured memory. Blank selects half.</small></div>
						<div class="field"><label for="start-cpu">Virtual CPUs</label><input id="start-cpu" name="cpu" type="number" min="1" value="1" /></div>
						<div class="field"><label for="start-nested-virtualization">Nested virtualization (opt in)</label><input id="start-nested-virtualization" name="nested_virtualization" type="checkbox" style="width:auto;" /><small class="section-note">Expose host-supported VMX/SVM to the guest. Requires nested virtualization enabled in host KVM; checkpoints are unsupported.</small></div>
						<div class="field"><label for="start-activity-timeout">Activity timeout</label><input id="start-activity-timeout" name="activity_timeout" value="0" placeholder="5m" /><small class="section-note">Pause after this idle duration (e.g. 5m). 0 disables. Idle means below 1% host CPU and no NIC traffic.</small></div>
						<div class="field"><label for="start-activity-disk-timeout">RAM-to-disk timeout</label><input id="start-activity-disk-timeout" name="activity_disk_timeout" value="0" placeholder="15m" /><small class="section-note">Total idle duration before releasing RAM; must exceed Activity timeout. 0 disables. Requires disk-backed TMPDIR.</small></div>
						<div class="field"><label for="start-activity-wake">Automatic network wake</label><select id="start-activity-wake" name="wake_on_network"><option value="true">Enabled (incoming NIC traffic)</option><option value="false">Disabled (manual Resume)</option></select></div>
						<div class="field"><label for="start-kernel">Kernel image</label><input id="start-kernel" name="kernel" value="bzImage" /></div>
						<div class="field"><label for="start-initrd">Initial RAM disk</label><input id="start-initrd" name="initrd" value="initramfs.cpio.gz" /></div>
			<div class="field base-disk-field"><label for="base-disk">Base disk</label><select name="base_disk" id="base-disk" aria-describedby="base-disk-status"><option value="">none</option></select><div class="status" id="base-disk-status" role="status" aria-live="polite"></div></div>
						<div class="field"><label for="start-auto-cow">Automatically configure CoW disks</label><input id="start-auto-cow" name="auto_cow" type="checkbox" style="width:auto;" aria-describedby="start-auto-cow-note" /><small id="start-auto-cow-note" class="section-note">Keep custom base images unchanged and generate per-VM overlay paths. Use a CoW base or writable local Block device below; leave the overlay blank. Catalog Base disks already use automatic CoW.</small></div>
						<div class="field"><label for="start-vsock">Guest vsock proxy port (optional)</label><input id="start-vsock" name="vsock" type="number" min="1" max="4294967295" step="1" placeholder="1024" /><small class="section-note">Forward to guest Unix sockets; requires a compatible kube-vm-init.</small></div>
          </div>
					<fieldset style="margin-top:20px;">
						<legend>Network interfaces</legend>
						<p class="section-note">Choose NAT or TAP for each interface. TAP names default to the machine ID and interface number; custom names are optional. Remove every row for a VM without NICs. To register a new VM with kube-vm-switch before boot, select TAP, set a guest MAC, and check Add to kube-vm-switch on that interface.</p>
						<p class="section-note" id="switch-availability"></p>
						<div id="nic-rows" class="nic-rows"></div>
						<div class="actions"><button class="ghost" id="nic-add" type="button" aria-label="Add network interface">+ Add interface</button></div>
					</fieldset>
					<div class="advanced-wrap">
					  <button class="ghost advanced-toggle" id="advanced-toggle" type="button" aria-expanded="false">Show advanced</button>
					</div>
          <div id="advanced-start-fields" class="advanced">
            <div class="grid compact-grid" style="margin-top:8px;">
							<div class="field"><label for="start-firmware">Firmware image (optional)</label><input id="start-firmware" name="firmware" /></div>
							<div class="field"><label for="start-iso">ISO image (optional)</label><input id="start-iso" name="iso" /></div>
							<div class="field"><label for="start-vsock-cid">Guest vsock CID (optional)</label><input id="start-vsock-cid" name="vsock-cid" type="number" min="3" max="4294967295" step="1" placeholder="3" /></div>
							<div class="field"><label for="start-io-uring">io_uring block I/O (experimental)</label><input id="start-io-uring" name="io_uring_block" type="checkbox" style="width:auto;" /><small class="section-note">Opt in for raw file-backed disks only. Falls back to synchronous I/O when unavailable; CoW disks are not accelerated.</small></div>
							<div class="field"><label for="start-io-uring-depth">io_uring queue depth</label><input id="start-io-uring-depth" name="io_uring_queue_depth" type="number" min="0" max="256" step="1" value="32" /><small class="section-note">1–256 requests per batch; 0 selects the default (32).</small></div>
			  <div class="field" style="grid-column: 1 / -1;"><label>Cmdline</label><input name="cmdline" value="console=hvc0 root=/dev/vda reboot=t" /></div>
							<div class="field"><label>Resume from checkpoint</label><input name="snapshot" placeholder="/tmp/kube-vm/vm.snap" /><small class="section-note">Uses saved CPU, memory, disks, and networking instead of the boot fields. Keep the checkpoint's sibling storage directory alongside it.</small></div>
							<div class="field"><label><input type="checkbox" id="start-no-encryption" /> Plaintext checkpoint input (this launch only)</label><small class="section-note">Requires a checkpoint path and confirmation. Rejects encrypted input; does not disable encryption of future memory writes. Never saved in configurations or history.</small></div>
              <div class="field"><label>CoW base</label><input name="cow_base" placeholder="/var/lib/kube-vm/base.img" /></div>
              <div class="field"><label>CoW overlay</label><input name="cow_overlay" placeholder="/var/lib/kube-vm/vm.overlay" /></div>
            </div>
					<div style="margin-top:10px; display:flex; align-items:center; gap:8px;">
				<input id="start-serial-console" name="serial_console" type="checkbox" style="width:auto;" />
				<label for="start-serial-console" style="margin:0;">Serial console (ttyS0)</label>
			</div>
			<div class="status">With automatic CoW enabled, enter only the CoW base; kube-vm chooses the overlay path. Set both CoW fields for a manual overlay. Read-only, remote, memory and already configured CoW blocks are left unchanged.</div>
            <div style="margin-top:10px"><label>Block devices (comma or newline separated)</label><textarea name="block"></textarea></div>
					<div style="margin-top:10px; display:flex; align-items:center; gap:8px;">
						<input id="start-connect" type="checkbox" checked style="width:auto;" />
						<label for="start-connect" style="margin:0;">Auto-connect web console after VM start</label>
					</div>
          </div>
					<fieldset id="ssh-access-fields" style="margin-top:20px;">
						<legend>Automatic SSH access (optional)</legend>
						<label style="display:flex; align-items:center; gap:8px;"><input id="ssh-access-enabled" type="checkbox" style="width:auto;" />Install this VM's SSH public key before boot</label>
						<div class="grid compact-grid">
							<div class="field"><label for="ssh-access-user">Guest username (and/or home required when enabled)</label><input id="ssh-access-user" placeholder="root" autocomplete="off" /></div>
							<div class="field"><label for="ssh-access-home">Guest home path</label><input id="ssh-access-home" placeholder="/root" autocomplete="off" /></div>
						</div>
						<p class="section-note">Opt in using a catalog base disk, an automatic CoW image or both fresh manual CoW fields, never a checkpoint. The guest's /etc/passwd resolves the user, home, and UID/GID. The daemon generates a per-VM key pair; only the public key enters the disk, preserving existing authorized_keys. The guest's .ssh directory uses 0700 and authorized_keys uses 0600 with guest ownership. An SSH server must already exist in the guest. Connect with <code>kubevmctl ssh UID</code>, matching this VM's Machine ID to the private key held by the daemon. Configurations, templates and history retain the opt-in and guest account settings, never generated keys. Each launch provisions its own VM key.</p>
					</fieldset>
					<fieldset id="provision-fields" style="margin-top:20px;">
						<legend>Guest files and directories (optional)</legend>
						<p class="section-note">Upload files from this browser into a fresh private CoW disk before boot. Select a base disk above or provide both CoW fields. Requires a clean raw ext4 image; existing files are never replaced. Up to 128 entries and 4 MiB total. Uploads are not saved in configurations or history; the guest overlay retains them unencrypted.</p>
						<div id="provision-rows"></div>
						<div class="actions"><button class="ghost" id="provision-add-file" type="button">Add file upload</button><button class="ghost" id="provision-add-directory" type="button">Add directory</button><button class="ghost" id="provision-clear" type="button">Clear uploads</button></div>
					</fieldset>
					<div class="actions"><button class="primary" type="submit">Start virtual machine</button><button class="ghost" type="button" data-reveal="saved-configurations">Use a saved configuration</button></div>
        </form>
      </div>
		</details>

` + automationHTML + `
		<details class="panel" id="saved-configurations">
			<summary><div><strong>Configuration library</strong><small>Save a setup once. Launch it again in a click.</small></div></summary>
			<div class="content" id="saved-config-content">
				<div class="config-tools">
					<div class="field">
						<label>Configuration name</label>
						<input id="config-name" placeholder="example: ubuntu-ci" />
					</div>
				<div class="actions">
					<button class="primary" id="config-save" type="button">Save Current Form</button>
					<button class="ghost" id="config-clear-recent" type="button">Clear Recent</button>
				</div>
				</div>
				<div class="status" id="config-status"></div>
				<div id="saved-config-list" style="margin-top:10px; overflow:auto;">
					<table>
						<thead><tr><th>Name</th><th>Type</th><th>Summary</th><th>Saved</th><th>Actions</th></tr></thead>
						<tbody id="config-rows"></tbody>
					</table>
				</div>
			</div>
		</details>

		<details class="panel" id="switch-panel">
			<summary><div><strong>Network switch</strong><small>Logical TAP port connections</small></div></summary>
			<div class="content">
				<p class="section-note">Live registrations from kube-vm-switch on a 3D switch with 32 logical ports in four banks. Additional banks scroll within the front panel. Hover, focus, or tap a port to inspect its VM, guest MAC, and TAP interface. Port numbers are logical positions, not physical sockets.</p>
				<div class="actions"><button type="button" class="ghost" id="switch-refresh">Refresh switch</button></div>
				<p class="section-note" id="switch-status" role="status" aria-live="polite">Open this section to load switch ports.</p>
				<div class="switch-layout">
					<div id="switch-ports"></div>
					<div><h3 id="switch-details-heading">Port details</h3><div class="switch-details-scroll" tabindex="0" role="region" aria-labelledby="switch-details-heading"><table class="switch-details" id="switch-details" aria-labelledby="switch-details-heading"></table></div><div class="actions"><button type="button" class="danger" id="switch-remove" disabled>Disconnect VM</button></div></div>
				</div>
				<form class="switch-connect" id="switch-connect">
					<div class="field"><label for="switch-vm-nic">Existing VM / TAP interface</label><select id="switch-vm-nic" required></select></div>
					<div class="field"><label for="switch-guest-mac">Actual guest MAC</label><input id="switch-guest-mac" placeholder="02:00:00:00:00:01" pattern="(?:[0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}" required disabled /></div>
					<button type="submit" class="primary" id="switch-add" disabled>Connect VM</button>
				</form>
				<p class="section-note">Connect a running or paused VM's TAP NIC. A configured guest MAC is filled automatically; otherwise enter the actual MAC used inside the guest, not the host TAP MAC. This does not change the guest's MAC. NAT interfaces are not eligible. Registration does not provide DHCP or create a TAP; connections are removed when the VM stops.</p>
			</div>
		</details>

		<details class="panel" id="memory-keys-panel">
			<summary><div><strong>Memory encryption</strong><small>Daemon-wide protection for RAM spills and checkpoints</small></div></summary>
			<div class="content">
				<p class="section-note">The daemon defaults to --memory-key-dir /var/lib/kube-vm/keys and encrypts manual and automatic idle RAM spills and supported checkpoints. Without an active key, default writes fail closed. Ordinary VMs can explicitly choose plaintext for a manual action; automatic idle spills remain encrypted. Protected secret-injected VMs reject plaintext. Live VSock checkpoints remain unsupported. Symmetric memory encryption is separate from HTTPS certificate settings.</p>
				<p id="memory-keys-summary" class="status">Open this section to load encryption status.</p>
				<div class="actions">
					<button type="button" class="ghost" id="memory-keys-refresh">Refresh status</button>
					<button type="button" class="primary" id="memory-keys-generate" disabled>Generate key</button>
				</div>
				<div class="grid" style="margin-top:20px;">
					<div class="field"><label for="memory-keys-file">Import raw key file (exactly 32 bytes)</label><input type="file" id="memory-keys-file" disabled /><button type="button" class="ghost" id="memory-keys-import" disabled>Import key over HTTPS</button></div>
					<div class="field"><label for="memory-keys-select">Retained key fingerprints</label><select id="memory-keys-select" disabled></select><button type="button" class="ghost" id="memory-keys-activate" disabled>Activate selected key</button></div>
				</div>
				<p class="status" id="memory-keys-status" role="status" aria-live="polite"></p>
				<p class="section-note">A web token is mandatory. Imports require HTTPS even on loopback. Generate/import activates only the first key; explicitly activate later keys for future writes. All old keys must be retained for restore. There is no remote export, delete, or disable action. Key contents are never displayed or saved in browser storage.</p>
				<p class="section-note">The complete compressed checkpoint stream (RAM, CPU state, and configuration) is encrypted, but sibling guest disk images are NOT encrypted. Old plaintext files and backups are not retroactively encrypted. Back up the entire key directory offline, separately encrypted and separate from snapshots; losing a required key makes encrypted data unrecoverable.</p>
				<p class="section-note">The key directory contains raw plaintext keys: keep it on separately protected storage, such as a separately unlocked encrypted volume. Theft of both keys and ciphertext defeats encryption. A compromised daemon or root can access memory. Protected-memory restores preserve RAM mlock guards, but transient serialization buffers are not guaranteed mlocked; disable or encrypt host swap. Sensitive injected memory may persist only while encryption is active; otherwise existing persistence blocks remain.</p>
			</div>
		</details>

		<details class="panel" id="connection-settings">
			<summary><div><strong>Connection settings</strong><small>API authentication for this browser</small></div></summary>
			<div class="content"><label for="token">Bearer token (optional)</label><input type="password" id="token" autocomplete="off" placeholder="Matches the server's web token" /><p class="section-note">Stored in local storage for this browser origin. Only use a trusted browser.</p></div>
		</details>
  </main>

  <script>
    const cards = document.getElementById('cards');
    const rows = document.getElementById('vm-rows');
    const startFormEl = document.getElementById('start-form');
    const statusEl = document.getElementById('status');
	const startConnectEl = document.getElementById('start-connect');
    const tokenEl = document.getElementById('token');
	const themeToggleEl = document.getElementById('theme-toggle');
	const nicRowsEl = document.getElementById('nic-rows');
	const ioUringEl = document.getElementById('start-io-uring');
	const ioUringDepthEl = document.getElementById('start-io-uring-depth');
	const serialConsoleEl = document.getElementById('start-serial-console');
	const cmdlineInputEl = document.querySelector('input[name="cmdline"]');
	const configNameEl = document.getElementById('config-name');
	const configRowsEl = document.getElementById('config-rows');
	const configStatusEl = document.getElementById('config-status');
	const configSaveEl = document.getElementById('config-save');
	const configClearRecentEl = document.getElementById('config-clear-recent');
	const configPanelEl = document.getElementById('saved-configurations');
	const baseDiskSelectEl = document.getElementById('base-disk');
	const advancedToggleEl = document.getElementById('advanced-toggle');
	const advancedFieldsEl = document.getElementById('advanced-start-fields');
	const consoleTermEl = document.getElementById('console-terminal');
	const consoleHint = document.getElementById('console-hint');
    const consoleUID = document.getElementById('console-uid');
    const consoleStatus = document.getElementById('console-status');
	const consoleShareModeEl = document.getElementById('console-share-mode');
	const fallbackControls = document.getElementById('console-fallback-controls');
	const fallbackInput = document.getElementById('console-fallback-input');

    let consoleSessionID = '';
		let consoleSessionUID = '';
		let consoleOpenGeneration = 0;
    let consolePollTimer = null;
	let consoleOffset = 0;
	let consoleReadOnly = false;
	let consoleShared = false;
	let term = null;
	let inputBuffer = '';
	let inputFlushTimer = null;
	let fallbackMode = false;
	let consoleDecoder = createConsoleDecoder();
	const savedConfigKey = 'kubevm_web_saved_configs_v1';
	const recentConfigKey = 'kubevm_web_recent_configs_v1';
	const savedConfigVisibilityKey = 'kubevm_web_saved_configs_visible_v1';
	let skipRememberRecentOnce = false;

    tokenEl.value = localStorage.getItem('kubevm_web_token') || '';
		const builderEnabled = __BUILDER_ENABLED__;
		const switchEnabled = __SWITCH_ENABLED__;
		document.getElementById('switch-availability').textContent = switchEnabled
			? 'kube-vm-switch registration is available for TAP interfaces.'
			: 'kube-vm-switch registration is unavailable: configure kube_vm.switch_socket (or --switch-socket) and a VM web token on the server, then restart it.';
		const builderButton = document.getElementById('open-builder');
		function updateBuilderNavigation() {
			builderButton.disabled = !builderEnabled || !tokenEl.value.trim();
			builderButton.title = !builderEnabled ? 'Builder integration is not configured (requires a builder socket and VM web token).' : !tokenEl.value.trim() ? 'Enter your VM token in Connection settings.' : 'Build and sign images using your VM connection.';
		}
		tokenEl.addEventListener('input', updateBuilderNavigation);
		builderButton.addEventListener('click', function() {
			if (!builderEnabled || !tokenEl.value.trim()) return;
			localStorage.setItem('kubevm_web_token', tokenEl.value.trim());
			window.location.assign('/builder/');
		});
		updateBuilderNavigation();
		if (startConnectEl) {
			const savedAutoConnect = localStorage.getItem('kubevm_web_autoconnect');
			if (savedAutoConnect !== null) {
				startConnectEl.checked = savedAutoConnect === '1';
			}
			startConnectEl.addEventListener('change', function() {
				localStorage.setItem('kubevm_web_autoconnect', startConnectEl.checked ? '1' : '0');
			});
		}
		function addNICRow(nic = {}) {
			const row = document.createElement('div');
			row.className = 'nic-row';
			const controls = document.createElement('div');
			controls.className = 'nic-controls';
			const modeLabel = document.createElement('label');
			modeLabel.textContent = 'Network type';
			const mode = document.createElement('select');
			mode.dataset.nic = 'mode';
			for (const [value, title] of [['none', 'None'], ['nat', 'NAT'], ['tap', 'TAP'], ['tap-vhost', 'TAP + vhost-net (unavailable)']]) {
				const option = document.createElement('option');
				option.value = value;
				option.textContent = title;
				mode.appendChild(option);
			}
			mode.value = nic.nat ? 'nat' : nic.vhost ? 'tap-vhost' : (nic.tap || nic.auto_tap) ? 'tap' : 'none';
			modeLabel.appendChild(mode);
			controls.appendChild(modeLabel);
			const tapLabel = document.createElement('label');
			tapLabel.textContent = 'TAP interface name (optional)';
			const tap = document.createElement('input');
			tap.type = 'text';
			tap.value = nic.tap || '';
			tap.dataset.nic = 'tap';
			tap.dataset.autoTap = nic.auto_tap ? 'true' : 'false';
			tap.disabled = mode.value !== 'tap' && mode.value !== 'tap-vhost';
			tap.addEventListener('input', () => { tap.dataset.autoTap = 'false'; });
			tapLabel.appendChild(tap);
			controls.appendChild(tapLabel);
			const macLabel = document.createElement('label');
			macLabel.textContent = 'Guest MAC address (optional)';
			const macControls = document.createElement('div');
			macControls.className = 'nic-mac-controls';
			const mac = document.createElement('input');
			mac.type = 'text';
			mac.placeholder = '02:00:00:00:00:01';
			mac.value = nic.mac || '';
			mac.dataset.nic = 'mac';
			macLabel.appendChild(mac);
			macControls.appendChild(macLabel);
			const generateMAC = document.createElement('button');
			generateMAC.type = 'button';
			generateMAC.className = 'ghost';
			generateMAC.textContent = 'Generate';
			generateMAC.dataset.nic = 'generate-mac';
			generateMAC.setAttribute('aria-label', 'Generate guest MAC address');
			generateMAC.addEventListener('click', () => {
				const bytes = crypto.getRandomValues(new Uint8Array(6));
				bytes[0] = (bytes[0] & 0xfe) | 0x02;
				mac.value = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join(':');
			});
			macControls.appendChild(generateMAC);
			controls.appendChild(macControls);
			const switchLabel = document.createElement('label');
			switchLabel.className = 'nic-switch';
			const switchInput = document.createElement('input');
			switchInput.type = 'checkbox';
			switchInput.dataset.nic = 'switch';
			switchInput.checked = !!nic.switch;
			switchInput.disabled = !switchEnabled || mode.value !== 'tap';
			switchLabel.appendChild(switchInput);
			switchLabel.appendChild(document.createTextNode('Add to kube-vm-switch before boot (requires guest MAC)'));
			controls.appendChild(switchLabel);
			mode.addEventListener('change', () => {
				switchInput.disabled = !switchEnabled || mode.value !== 'tap';
				if (mode.value !== 'tap') switchInput.checked = false;
			});
			const remove = document.createElement('button');
			remove.type = 'button';
			remove.className = 'ghost';
			remove.textContent = '− Remove interface';
			remove.setAttribute('aria-label', 'Remove network interface');
			remove.addEventListener('click', () => { row.remove(); syncAutoTAPNames(); });
			controls.appendChild(remove);
			row.appendChild(controls);
			nicRowsEl.appendChild(row);
			mode.addEventListener('change', () => {
				tap.disabled = mode.value !== 'tap' && mode.value !== 'tap-vhost';
				if (!tap.disabled && !tap.value.trim()) tap.dataset.autoTap = 'true';
				syncAutoTAPNames();
			});
			syncAutoTAPNames();
		}
		function syncAutoTAPNames() {
			const uidInput = document.getElementById('start-uid');
			for (const [index, row] of Array.from(nicRowsEl.children).entries()) {
				const mode = row.querySelector('[data-nic="mode"]').value;
				const tap = row.querySelector('[data-nic="tap"]');
				if ((mode !== 'tap' && mode !== 'tap-vhost') || (tap.value.trim() && tap.dataset.autoTap !== 'true')) continue;
				if (!uidInput.value.trim()) {
					const random = crypto.getRandomValues(new Uint8Array(6));
					uidInput.value = Array.from(random, value => 'abcdefghijklmnopqrstuvwxyz0123456789'[value % 36]).join('');
				}
				const uid = uidInput.value.trim();
				const suffix = '-' + (index + 1);
				const safeUID = uid.replace(/[^a-zA-Z0-9_-]/g, '-');
				let name = safeUID + suffix;
				if (name.length > 15) {
					let hash = 2166136261;
					for (const char of uid) hash = Math.imul(hash ^ char.charCodeAt(0), 16777619);
					const end = '-' + (hash >>> 0).toString(16).padStart(8, '0') + suffix;
					name = safeUID.slice(0, 15 - end.length) + end;
				}
				tap.value = name;
				tap.dataset.autoTap = 'true';
			}
		}
		document.getElementById('start-uid').addEventListener('input', syncAutoTAPNames);
		document.getElementById('nic-add').addEventListener('click', () => addNICRow());
		addNICRow();
		if (serialConsoleEl && cmdlineInputEl) {
			serialConsoleEl.addEventListener('change', function() {
				const virtioDefault = 'console=hvc0 root=/dev/vda reboot=t';
				const serialDefault = 'console=ttyS0 root=/dev/vda reboot=t';
				if (serialConsoleEl.checked && cmdlineInputEl.value.trim() === virtioDefault) {
					cmdlineInputEl.value = serialDefault;
				} else if (!serialConsoleEl.checked && cmdlineInputEl.value.trim() === serialDefault) {
					cmdlineInputEl.value = virtioDefault;
				}
			});
		}

		function toggleAdvancedFields() {
			if (!advancedFieldsEl || !advancedToggleEl) {
				return;
			}
			const open = advancedFieldsEl.classList.toggle('open');
			advancedToggleEl.textContent = open ? 'Hide advanced' : 'Show advanced';
			advancedToggleEl.setAttribute('aria-expanded', String(open));
		}

		if (advancedToggleEl && advancedFieldsEl) {
			advancedToggleEl.addEventListener('click', toggleAdvancedFields);
		}

		function nowISO() {
			return new Date().toISOString();
		}

		function safeParseJSON(raw, fallback) {
			try {
				const parsed = JSON.parse(raw);
				return parsed == null ? fallback : parsed;
			} catch (_) {
				return fallback;
			}
		}

		let baseDiskRequest = 0;
		async function refreshBaseDiskOptions() {
			if (!baseDiskSelectEl) return;
			const request = ++baseDiskRequest;
			const requestToken = token();
			const diskStatus = document.getElementById('base-disk-status');
			try {
				const body = await api('/api/v1/disks/base', {cache: 'no-store'});
				if (request !== baseDiskRequest || requestToken !== token()) return;
				const disks = Array.isArray(body && body.disks) ? body.disks : [];
				const current = baseDiskSelectEl.value;
				baseDiskSelectEl.replaceChildren();
				const none = document.createElement('option');
				none.value = '';
				none.textContent = 'none';
				baseDiskSelectEl.appendChild(none);
				for (const path of disks) {
					const option = document.createElement('option');
					option.value = path;
					option.textContent = String(path).replace(/^.*\/base-disks\//, '');
					baseDiskSelectEl.appendChild(option);
				}
				if (disks.includes(current)) {
					baseDiskSelectEl.value = current;
				}
				diskStatus.textContent = disks.length ? '' : 'No base disks found in the configured image directories.';
			} catch (err) {
				if (request !== baseDiskRequest || requestToken !== token()) return;
				diskStatus.textContent = 'Unable to load base disks: ' + err.message + '. Check the connection token and configured image directories.';
			}
		}

		function initBaseDiskOptions() {
			tokenEl.addEventListener('change', () => {
				localStorage.setItem('kubevm_web_token', token());
				refreshBaseDiskOptions();
			});
			const launchPanel = document.getElementById('launch-panel');
			const refreshOpenForm = () => {
				if (launchPanel.open && !document.hidden) refreshBaseDiskOptions();
			};
			launchPanel.addEventListener('toggle', refreshOpenForm);
			window.addEventListener('focus', refreshOpenForm);
			document.addEventListener('visibilitychange', refreshOpenForm);
			refreshBaseDiskOptions();
		}

		function loadSavedConfigs() {
			if (!window.__kubevmGlobalConfigs || !Array.isArray(window.__kubevmGlobalConfigs)) {
				return [];
			}
			return window.__kubevmGlobalConfigs.filter(function(item) {
				return !!item;
			});
		}

		function saveSavedConfigs(items) {
			return items || [];
		}

		async function saveConfigToServer(cfg, name, id, source = 'saved', timestamps = {}, importOnly = false) {
			const body = await api('/api/v1/configs/global', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ id: id || '', name: name, source: source, payload: normalizeConfigPayload(cfg),
					created_at: timestamps.created_at, updated_at: timestamps.updated_at,
					...(importOnly ? {import_only: true} : {}) })
			});
			return body && body.config ? body.config : null;
		}

		async function promoteConfigOnServer(id) {
			const body = await api('/api/v1/configs/promote', {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({id: id})
			});
			return body && body.config ? body.config : null;
		}

		async function deleteConfigFromServer(id) {
			await api('/api/v1/configs/global?id=' + encodeURIComponent(id), { method: 'DELETE' });
		}

		function loadRecentConfigs() {
			const items = safeParseJSON(localStorage.getItem(recentConfigKey) || '[]', []);
			return Array.isArray(items) ? items : [];
		}

		function saveRecentConfigs(items) {
			localStorage.setItem(recentConfigKey, JSON.stringify((items || []).map(function(item) {
				return { ...item, payload: normalizeConfigPayload(item.payload || {}) };
			})));
		}

		function guestVSockPortFromCmdline(cmdline) {
			const match = String(cmdline || '').match(/(?:^|\s)ginit\.vsock_port=(\S+)/);
			return match ? match[1] : '';
		}

		function configNICs(cfg) {
			if (Array.isArray(cfg.nics)) {
				return cfg.nics.map(nic => ({
					tap: String((nic && nic.tap) || '').trim(),
					nat: !!(nic && nic.nat),
					vhost: !!(nic && nic.vhost),
					...(nic && String(nic.mac || '').trim() ? {mac: String(nic.mac).trim()} : {}),
					...(nic && nic.switch ? {switch: true} : {}),
					...(nic && nic.auto_tap ? {auto_tap: true} : {})
				}));
			}
			return cfg.tap || cfg.nat || cfg.vhost
				? [{tap: String(cfg.tap || '').trim(), nat: !!cfg.nat, vhost: !!cfg.vhost}]
				: [];
		}

		function normalizeConfigPayload(cfg) {
			// Only reusable settings belong here, never no_encryption, uploaded files or generated SSH keys.
			const extracted = normalizeBlockFields(cfg.block, cfg.cow_base, cfg.cow_overlay);
			const nics = configNICs(cfg);
			const first = nics[0] || {tap: '', nat: false, vhost: false};
			return {
				uid: String(cfg.uid || '').trim(),
				mem: String(cfg.mem || '').trim(),
				memory_balancing: cfg.memory_balancing === true,
				nested_virtualization: cfg.nested_virtualization === true,
				...(cfg.memory_min !== undefined && cfg.memory_min !== '' ? {memory_min: Number(cfg.memory_min)} : {}),
				cpu: String(cfg.cpu || '').trim(),
				activity_timeout: String(cfg.activity_timeout || '0').trim(),
				activity_disk_timeout: String(cfg.activity_disk_timeout || '0').trim(),
				wake_on_network: cfg.wake_on_network !== false && cfg.wake_on_network !== 'false',
				kernel: String(cfg.kernel || '').trim(),
				initrd: String(cfg.initrd || '').trim(),
				firmware: String(cfg.firmware || '').trim(),
				iso: String(cfg.iso || '').trim(),
				serial_console: !!cfg.serial_console,
				base_disk: String(cfg.base_disk || '').trim(),
				auto_cow: cfg.auto_cow === true,
				...(cfg.ssh_access ? {ssh_access: {
					...(cfg.ssh_access.user ? {user: String(cfg.ssh_access.user).trim()} : {}),
					...(cfg.ssh_access.home ? {home: String(cfg.ssh_access.home).trim()} : {})
				}} : {}),
				nics: nics,
				tap: first.tap,
				nat: first.nat,
				vhost: first.vhost,
				vsock: String(cfg.vsock || guestVSockPortFromCmdline(cfg.cmdline)).trim(),
				'vsock-cid': String(cfg['vsock-cid'] || '').trim(),
				io_uring_block: !!cfg.io_uring_block,
				io_uring_queue_depth: Number(cfg.io_uring_queue_depth || 32),
				snapshot: String(cfg.snapshot || '').trim(),
				cow_base: extracted.cow_base,
				cow_overlay: extracted.cow_overlay,
				cmdline: String(cfg.cmdline || '').trim(),
				block: extracted.block
			};
		}

		function normalizeBlockFields(rawBlock, rawCowBase, rawCowOverlay) {
			const blocks = blockValueToList(rawBlock);
			let cowBase = String(rawCowBase || '').trim();
			let cowOverlay = String(rawCowOverlay || '').trim();
			const remaining = [];
			for (const spec of blocks) {
				const parsed = parseCOWBlockSpec(spec);
				if (parsed && cowBase === '' && cowOverlay === '') {
					cowBase = parsed.base;
					cowOverlay = parsed.overlay;
					continue;
				}
				remaining.push(spec);
			}
			return {
				cow_base: cowBase,
				cow_overlay: cowOverlay,
				block: remaining.join('\n')
			};
		}

		function blockValueToList(value) {
			if (Array.isArray(value)) {
				return value.map(function(item) {
					return String(item || '').trim();
				}).filter(Boolean);
			}
			const text = String(value || '').trim();
			if (text === '') {
				return [];
			}
			return text.split(/\n|,/).map(function(item) {
				return String(item || '').trim();
			}).filter(Boolean);
		}

		function parseCOWBlockSpec(spec) {
			const raw = String(spec || '').trim();
			if (!raw.startsWith('cow:')) {
				return null;
			}
			const body = raw.slice(4);
			const q = body.indexOf('?');
			const base = q >= 0 ? body.slice(0, q) : body;
			const query = q >= 0 ? body.slice(q + 1) : '';
			const params = new URLSearchParams(query);
			const overlay = params.get('overlay') || '';
			if (base === '' || overlay === '') {
				return null;
			}
			return {
				base: decodeURIComponent(base),
				overlay: overlay
			};
		}

		function clearSSHAccess() {
			document.getElementById('ssh-access-enabled').checked = false;
			document.getElementById('ssh-access-user').value = '';
			document.getElementById('ssh-access-home').value = '';
		}

		function collectSSHAccess(config) {
			if (!document.getElementById('ssh-access-enabled').checked) return null;
			const user = document.getElementById('ssh-access-user').value.trim();
			const home = document.getElementById('ssh-access-home').value.trim();
			if (!user && !home) throw new Error('Automatic SSH access requires a guest username and/or home path.');
			if (config.snapshot || !(config.base_disk || (config.cow_base && (config.cow_overlay || config.auto_cow)) || (config.auto_cow && blockValueToList(config.block).length))) {
				throw new Error('Automatic SSH access requires a base disk, an automatic CoW image or both fresh manual CoW fields, and cannot resume a checkpoint.');
			}
			return {...(user ? {user} : {}), ...(home ? {home} : {})};
		}

		function addProvisionRow(directory) {
			const container = document.getElementById('provision-rows');
			if (container.children.length >= 128) {
				statusEl.textContent = 'At most 128 provisioning entries are allowed.';
				return;
			}
			const row = document.createElement('div');
			row.className = 'grid compact-grid';
			row.style.marginBottom = '16px';
			row.dataset.directory = String(directory);
			function field(title, key, type, value) {
				const label = document.createElement('label');
				label.textContent = title;
				const input = document.createElement('input');
				input.type = type;
				input.dataset.provision = key;
				input.autocomplete = 'off';
				if (value !== undefined) input.value = value;
				label.appendChild(input);
				row.appendChild(label);
				return input;
			}
			field(directory ? 'Guest directory path' : 'Guest file path', 'path', 'text', '').required = true;
			if (!directory) field('Local browser file', 'file', 'file').required = true;
			const mode = field('Octal permissions (optional)', 'mode', 'text', '');
			mode.placeholder = directory ? '0700' : '0600';
			mode.pattern = '0?[0-7]{3}';
			for (const key of ['uid', 'gid']) {
				const owner = field(key.toUpperCase() + ' (optional)', key, 'number', '');
				owner.min = '0'; owner.max = '4294967295'; owner.step = '1'; owner.placeholder = '0';
			}
			const remove = document.createElement('button');
			remove.type = 'button'; remove.className = 'ghost'; remove.textContent = 'Remove entry';
			remove.addEventListener('click', () => row.remove());
			row.appendChild(remove);
			container.appendChild(row);
		}

		function clearProvisionRows() {
			document.getElementById('provision-rows').replaceChildren();
		}

		async function collectProvisionEntries(config) {
			const rows = Array.from(document.getElementById('provision-rows').children);
			if (rows.length > 128) throw new Error('At most 128 provisioning entries are allowed.');
			if (rows.length && (config.snapshot || !(config.base_disk || (config.cow_base && (config.cow_overlay || config.auto_cow)) || (config.auto_cow && blockValueToList(config.block).length)))) {
				throw new Error('Guest provisioning requires a base disk, an automatic CoW image or both manual CoW fields, and cannot resume a checkpoint.');
			}
			let total = 0;
			const seen = new Set();
			const pending = rows.map(function(row) {
				const value = key => row.querySelector('[data-provision="' + key + '"]');
				const path = value('path').value;
				if (!path.startsWith('/') || path === '/' || path.includes('\0') || path.split('/').slice(1).some(part => !part || part === '.' || part === '..')) {
					throw new Error('Guest paths must be absolute and canonical, for example /etc/app/config.');
				}
				if (seen.has(path)) throw new Error('Duplicate guest path.');
				seen.add(path);
				const directory = row.dataset.directory === 'true';
				const entry = {path, directory};
				const mode = value('mode').value;
				if (mode) {
					if (!/^0?[0-7]{3}$/.test(mode)) throw new Error('Permissions must be octal, for example 0600.');
					entry.mode = mode;
				}
				for (const key of ['uid', 'gid']) {
					const raw = value(key).value;
					if (raw !== '') {
						const n = Number(raw);
						if (!/^\d+$/.test(raw) || !Number.isInteger(n) || n < 0 || n > 4294967295) throw new Error('UID and GID must be unsigned 32-bit integers.');
						entry[key] = n;
					}
				}
				const file = directory ? null : value('file').files[0];
				if (!directory && !file) throw new Error('Select a local file for every file entry.');
				total += file ? file.size : 0;
				if (total > 4 * 1024 * 1024) throw new Error('Uploaded content exceeds 4 MiB.');
				return {entry, file};
			});
			const entries = [];
			for (const {entry, file} of pending) {
				if (file) {
					const bytes = new Uint8Array(await file.arrayBuffer());
					let binary = '';
					for (let i = 0; i < bytes.length; i += 8192) {
						binary += String.fromCharCode(...bytes.subarray(i, i + 8192));
					}
					entry.data = btoa(binary);
				}
				entries.push(entry);
			}
			return entries;
		}

		function collectFormConfig() {
			const fd = new FormData(startFormEl);
			const memoryBalancing = startFormEl.elements.namedItem('memory_balancing')?.checked === true;
			const nestedVirtualization = startFormEl.elements.namedItem('nested_virtualization')?.checked === true;
			if (nestedVirtualization && String(fd.get('snapshot') || '').trim()) {
				throw new Error('Nested virtualization cannot be combined with checkpoint restore.');
			}
			const memoryMin = String(fd.get('memory_min') || '').trim();
			if (memoryMin && (!memoryBalancing || !Number.isInteger(Number(memoryMin)) || Number(memoryMin) <= 0 || Number(memoryMin) > Number(fd.get('mem')))) {
				throw new Error('Minimum memory requires balancing and must be positive and no greater than configured memory.');
			}
			const ioUring = !!(ioUringEl && ioUringEl.checked);
			const depth = Number(fd.get('io_uring_queue_depth') || 32);
			if (ioUring && (!Number.isInteger(depth) || depth < 0 || depth > 256)) {
				throw new Error('io_uring queue depth must be an integer between 1 and 256 (0 uses 32)');
			}
			const vsock = String(fd.get('vsock') || guestVSockPortFromCmdline(fd.get('cmdline'))).trim();
			const vsockCID = String(fd.get('vsock-cid') || '').trim();
			if (vsock && (!/^\d+$/.test(vsock) || Number(vsock) < 1 || Number(vsock) > 4294967295)) {
				throw new Error('guest vsock port must be an integer between 1 and 4294967295');
			}
			if (vsockCID && (!vsock || !/^\d+$/.test(vsockCID) || Number(vsockCID) < 3 || Number(vsockCID) > 4294967295)) {
				throw new Error('guest vsock CID requires a vsock port and must be an integer between 3 and 4294967295');
			}
			const nics = Array.from(nicRowsEl.children, (row, index) => {
				const value = key => row.querySelector('[data-nic="' + key + '"]');
				const mode = value('mode').value;
				const tapInput = value('tap');
				if ((mode === 'tap' || mode === 'tap-vhost') && !tapInput.value.trim()) {
					tapInput.dataset.autoTap = 'true';
					syncAutoTAPNames();
				}
				const tap = mode === 'tap' || mode === 'tap-vhost' ? tapInput.value.trim() : '';
				const mac = value('mac').value.trim();
				const useSwitch = mode === 'tap' && value('switch').checked;
				if (useSwitch && !switchEnabled) {
					throw new Error('kube-vm-switch registration requires a configured switch socket and VM web token on the server.');
				}
				if (useSwitch && !mac) {
					throw new Error('Network interface ' + (index + 1) + ' needs a guest MAC for kube-vm-switch.');
				}
				if (mode !== 'none' && mac && (!/^(?:[0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$/.test(mac) ||
					(parseInt(mac.slice(0, 2), 16) & 1) !== 0 || /^00:00:00:00:00:00$/i.test(mac))) {
					throw new Error('Network interface ' + (index + 1) + ' guest MAC must be a nonzero unicast address (six hexadecimal octets separated by colons).');
				}
				return {tap, nat: mode === 'nat', vhost: mode === 'tap-vhost',
					...(mac ? {mac: mac} : {}),
					...(useSwitch ? {switch: true} : {}),
					...(tap && tapInput.dataset.autoTap === 'true' ? {auto_tap: true} : {})};
			}).filter(nic => nic.tap || nic.nat || nic.vhost);
			const config = normalizeConfigPayload({
				uid: fd.get('uid'),
				mem: fd.get('mem'),
				memory_balancing: memoryBalancing,
				nested_virtualization: nestedVirtualization,
				...(memoryMin ? {memory_min: Number(memoryMin)} : {}),
				cpu: fd.get('cpu'),
				activity_timeout: fd.get('activity_timeout'),
				activity_disk_timeout: fd.get('activity_disk_timeout'),
				wake_on_network: fd.get('wake_on_network') !== 'false',
				kernel: fd.get('kernel'),
				initrd: fd.get('initrd'),
				firmware: fd.get('firmware'),
				iso: fd.get('iso'),
				serial_console: !!(serialConsoleEl && serialConsoleEl.checked),
				base_disk: fd.get('base_disk'),
				auto_cow: startFormEl.elements.namedItem('auto_cow')?.checked === true,
				nics: nics,
				vsock: vsock,
				'vsock-cid': vsockCID,
				io_uring_block: ioUring,
				io_uring_queue_depth: depth,
				snapshot: fd.get('snapshot'),
				cow_base: fd.get('cow_base'),
				cow_overlay: fd.get('cow_overlay'),
				cmdline: fd.get('cmdline'),
				block: fd.get('block')
			});
			if (config.auto_cow && config.snapshot) throw new Error('Automatic CoW cannot be combined with a checkpoint.');
			if (config.auto_cow && !(config.base_disk || config.cow_base || blockValueToList(config.block).length)) {
				throw new Error('Automatic CoW requires a base disk, CoW base or local block image.');
			}
			const sshAccess = collectSSHAccess(config);
			if (sshAccess) config.ssh_access = sshAccess;
			return config;
		}

		function applyFormConfig(cfg) {
			if (!startFormEl || !cfg) {
				return;
			}
			revealPanel('launch-panel');
			const plaintextInput = document.getElementById('start-no-encryption');
			if (plaintextInput) plaintextInput.checked = false;
			const balancingInput = startFormEl.elements.namedItem('memory_balancing');
			const minimumInput = startFormEl.elements.namedItem('memory_min');
			if (balancingInput) balancingInput.checked = cfg.memory_balancing === true;
			const nestedVirtualizationInput = startFormEl.elements.namedItem('nested_virtualization');
			if (nestedVirtualizationInput) nestedVirtualizationInput.checked = cfg.nested_virtualization === true;
			if (minimumInput) minimumInput.value = cfg.memory_min === undefined ? '' : String(cfg.memory_min);
			const autoCOWInput = startFormEl.elements.namedItem('auto_cow');
			if (autoCOWInput) autoCOWInput.checked = cfg.auto_cow === true;
			clearProvisionRows();
			clearSSHAccess();
			if (cfg.ssh_access) {
				document.getElementById('ssh-access-enabled').checked = true;
				document.getElementById('ssh-access-user').value = cfg.ssh_access.user || '';
				document.getElementById('ssh-access-home').value = cfg.ssh_access.home || '';
			}
			const fields = ['uid', 'mem', 'cpu', 'activity_timeout', 'activity_disk_timeout', 'kernel', 'initrd', 'firmware', 'iso', 'base_disk', 'vsock', 'vsock-cid', 'snapshot', 'cow_base', 'cow_overlay', 'cmdline', 'block'];
			for (const key of fields) {
				const el = startFormEl.elements.namedItem(key);
				if (el && typeof el.value !== 'undefined') {
					el.value = cfg[key] || (key === 'activity_timeout' || key === 'activity_disk_timeout' ? '0' : '');
				}
			}
			const activityWake = startFormEl.elements.namedItem('wake_on_network');
			if (activityWake) activityWake.value = String(cfg.wake_on_network !== false && cfg.wake_on_network !== 'false');
			nicRowsEl.replaceChildren();
			for (const nic of configNICs(cfg)) addNICRow(nic);
			syncAutoTAPNames();
			if (ioUringEl) {
				ioUringEl.checked = !!cfg.io_uring_block;
			}
			if (ioUringDepthEl) {
				ioUringDepthEl.value = String(cfg.io_uring_queue_depth || 32);
			}
			if (serialConsoleEl) {
				serialConsoleEl.checked = !!cfg.serial_console;
			}
		}

		function configSummary(cfg) {
			const network = configNICs(cfg).map(nic => nic.nat ? 'nat' : 'tap:' + nic.tap + (nic.vhost ? ' vhost' : '') + (nic.switch ? ' switch' : '')).join(', ') || 'none';
			const baseDisk = cfg.base_disk ? ', base ' + String(cfg.base_disk).replace(/^.*\/base-disks\//, '') : '';
			const serialMode = cfg.serial_console ? ', ttyS0' : '';
			const blockIO = cfg.io_uring_block ? ', io_uring depth ' + (cfg.io_uring_queue_depth || 32) : '';
			const automaticCOW = cfg.auto_cow ? ', automatic CoW' : '';
			const nestedVirtualization = cfg.nested_virtualization ? ', nested virtualization' : '';
			const balancing = cfg.memory_balancing ? ', balanced (min ' + (cfg.memory_min === undefined ? 'half' : cfg.memory_min + ' MiB') + ')' : '';
			const vsock = cfg.vsock ? ', vsock port ' + cfg.vsock : '';
			const storage = cfg.cow_base && (cfg.cow_overlay || cfg.auto_cow)
				? ', cow ' + cfg.cow_base + ' -> ' + (cfg.cow_overlay || 'automatic per-VM overlay')
				: (cfg.block ? ', block ' + String(cfg.block).split(/\n|,/).filter(Boolean).length : '');
			return 'mem ' + (cfg.mem || 'n/a') + ' MiB, cpu ' + (cfg.cpu || 'n/a') + ', ' + network + ', kernel ' + (cfg.kernel || 'n/a') + baseDisk + storage + automaticCOW + serialMode + blockIO + vsock + balancing + nestedVirtualization;
		}

		function newConfigID() {
			return String(Date.now()) + '-' + String(Math.floor(Math.random() * 100000));
		}

		async function loadGlobalConfigRows() {
			const body = await api('/api/v1/configs/global');
			return Array.isArray(body.configs) ? body.configs : [];
		}

		function renderConfigRows() {
			if (!configRowsEl) {
				return;
			}
			const saved = loadSavedConfigs();
			const rows = [];
			for (const item of saved) {
				rows.push({ source: item.source || 'saved', item: item });
			}
			rows.sort(function(a, b) {
				const at = String(a.item.updated_at || a.item.created_at || '');
				const bt = String(b.item.updated_at || b.item.created_at || '');
				if (at > bt) return -1;
				if (at < bt) return 1;
				return 0;
			});

			configRowsEl.textContent = '';
			if (rows.length === 0) {
				const empty = uiElement('tr');
				const cell = uiElement('td', 'mono', 'No saved or recent VM configurations yet.');
				cell.colSpan = 5;
				empty.appendChild(cell);
				configRowsEl.appendChild(empty);
				return;
			}

			for (const rec of rows) {
				const cfg = normalizeConfigPayload(rec.item.payload || {});
				const tr = document.createElement('tr');
				const savedAt = rec.item.updated_at || rec.item.created_at || '';
				for (const value of [rec.item.name || 'unnamed', rec.source, configSummary(cfg), savedAt]) {
					tr.appendChild(uiElement('td', 'mono', value));
				}
				const actions = uiElement('td');
				function action(label, className) {
					const button = uiElement('button', className, label);
					button.type = 'button';
					actions.appendChild(button);
					return button;
				}
				action('Load', 'ghost').addEventListener('click', function() {
					applyFormConfig(cfg);
					if (configStatusEl) {
						configStatusEl.textContent = 'loaded config "' + (rec.item.name || 'unnamed') + '"';
					}
				});

				action('Start', 'primary').addEventListener('click', async function() {
					applyFormConfig(cfg);
					if (startFormEl) {
						skipRememberRecentOnce = true;
						startFormEl.requestSubmit();
					}
				});

				if (rec.source === 'saved' || rec.source === 'recent') action('Template', 'ghost').addEventListener('click', async function() {
					try {
						await promoteConfigOnServer(rec.item.id);
						await refreshGlobalConfigs();
						if (configStatusEl) configStatusEl.textContent = 'promoted config "' + rec.item.name + '" to template';
					} catch (err) {
						if (configStatusEl) configStatusEl.textContent = 'template failed: ' + String(err.message || err);
					}
				});

				if (rec.source !== 'global') action('Delete', 'danger').addEventListener('click', async function() {
					try {
						await deleteConfigFromServer(rec.item.id);
						await refreshGlobalConfigs();
						if (configStatusEl) {
							configStatusEl.textContent = 'deleted config "' + (rec.item.name || 'unnamed') + '"';
						}
					} catch (err) {
						if (configStatusEl) {
							configStatusEl.textContent = 'delete failed: ' + String(err.message || err);
						}
					}
				});

				tr.appendChild(actions);
				configRowsEl.appendChild(tr);
			}
		}

	function setSavedConfigsVisible(visible) {
		const isVisible = !!visible;
		if (configPanelEl) configPanelEl.open = isVisible;
		localStorage.setItem(savedConfigVisibilityKey, isVisible ? '1' : '0');
	}

		async function saveCurrentConfig() {
			const name = String((configNameEl && configNameEl.value) || '').trim();
			if (name === '') {
				if (configStatusEl) {
					configStatusEl.textContent = 'enter a configuration name before saving';
				}
				return;
			}
			try {
				const cfg = collectFormConfig();
				const existing = loadSavedConfigs().find(function(x) {
					return x.source !== 'global' && String(x.name || '').toLowerCase() === name.toLowerCase();
				});
				await saveConfigToServer(cfg, name, existing ? existing.id : '', existing ? (existing.source || 'saved') : 'saved');
				await refreshGlobalConfigs();
				if (configStatusEl) {
					configStatusEl.textContent = 'saved config "' + name + '"';
				}
			} catch (err) {
				if (configStatusEl) {
					configStatusEl.textContent = 'save failed: ' + String(err.message || err);
				}
			}
		}

		async function rememberRecentConfig(cfg, uid) {
			await saveConfigToServer(cfg || {}, uid ? ('run:' + uid) : 'recent', newConfigID(), 'recent');
			await refreshGlobalConfigs();
		}

		function ensureDHCPInCmdline(cmdline, natEnabled) {
			if (!natEnabled) {
				return cmdline;
			}
			const base = String(cmdline || '').trim();
			if (base === '') {
				return 'ip=dhcp dhcp=true';
			}
			let out = base;
			if (/\bip=\S+/.test(out)) {
				out = out.replace(/\bip=\S+/, 'ip=dhcp');
			} else {
				out += ' ip=dhcp';
			}
			if (/\bdhcp=\S+/.test(out)) {
				out = out.replace(/\bdhcp=\S+/, 'dhcp=true');
			} else if (!/\bdhcp=true\b/.test(out)) {
				out += ' dhcp=true';
			}
			return out.trim();
		}

		function applyTheme(theme) {
			const dark = theme === 'dark';
			document.body.classList.toggle('dark', dark);
			if (themeToggleEl) {
				themeToggleEl.textContent = dark ? 'Light mode' : 'Dark mode';
			}
		}

		function initTheme() {
			let theme = localStorage.getItem('kubevm_web_theme');
			if (theme !== 'dark' && theme !== 'light') {
				theme = 'dark';
			}
			applyTheme(theme);
			if (themeToggleEl) {
				themeToggleEl.addEventListener('click', function() {
					const next = document.body.classList.contains('dark') ? 'light' : 'dark';
					localStorage.setItem('kubevm_web_theme', next);
					applyTheme(next);
				});
			}
		}

    function token() { return tokenEl.value.trim(); }

		function createConsoleDecoder() {
			if (typeof TextDecoder === 'undefined') {
				return null;
			}
			return new TextDecoder('utf-8', { fatal: false });
		}

		function resetConsoleDecoder() {
			consoleDecoder = createConsoleDecoder();
		}

		function base64ToBytes(b64) {
			const bin = atob(b64);
			const out = new Uint8Array(bin.length);
			for (let i = 0; i < bin.length; i++) {
				out[i] = bin.charCodeAt(i);
			}
			return out;
		}

		function decodeConsoleChunk(b64) {
			const bytes = base64ToBytes(b64);
			if (consoleDecoder) {
				return consoleDecoder.decode(bytes, { stream: true });
			}
			let s = '';
			for (let i = 0; i < bytes.length; i++) {
				s += String.fromCharCode(bytes[i]);
			}
			return s;
		}

    async function api(path, opts) {
      opts = opts || {};
      opts.headers = opts.headers || {};
      if (token() !== '') {
        const value = token();
        opts.headers['Authorization'] = 'Bearer ' + value;
        opts.headers['X-Auth-Token'] = value;
      }

      const res = await fetch(path, opts);
      const body = await res.json();
      if (!res.ok || !body.ok) {
        throw new Error((body && body.error) || ('request failed: ' + res.status));
      }
      return body;
    }

		let memoryKeysBusy = false;
		let memoryKeysState = null;
		function updateMemoryKeyControls() {
			const configured = memoryKeysState?.configured === true;
			const secure = window.location.protocol === 'https:';
			const select = document.getElementById('memory-keys-select');
			for (const [id, enabled] of [
				['memory-keys-refresh', true],
				['memory-keys-generate', configured],
				['memory-keys-file', configured && secure],
				['memory-keys-import', configured && secure],
				['memory-keys-select', configured && !!memoryKeysState?.keys?.length],
				['memory-keys-activate', configured && !!select?.value && select.value !== memoryKeysState?.active]
			]) {
				const element = document.getElementById(id);
				if (element) element.disabled = memoryKeysBusy || !enabled;
			}
		}
		function renderMemoryKeys(state) {
			memoryKeysState = state;
			const summary = document.getElementById('memory-keys-summary');
			if (summary) summary.textContent = !state.configured ? 'Not configured: start the daemon with --memory-key-dir.' :
				state.enabled ? 'Encryption active · Active key: ' + state.active : 'Configured, but no active key: RAM spills and checkpoint writes fail closed.';
			const select = document.getElementById('memory-keys-select');
			if (select) {
				const previous = select.value;
				select.textContent = '';
				for (const key of state.keys || []) {
					const option = document.createElement('option');
					option.value = key.id;
					option.textContent = key.id + (key.id === state.active ? ' (active)' : '');
					select.appendChild(option);
				}
				select.value = (state.keys || []).some(key => key.id === previous) ? previous : state.active || state.keys?.[0]?.id || '';
			}
			updateMemoryKeyControls();
		}
		async function manageMemoryKeys(operation) {
			if (memoryKeysBusy) return;
			const status = document.getElementById('memory-keys-status');
			if (!status) return;
			let bytes = null;
			let payload = null;
			memoryKeysBusy = true;
			updateMemoryKeyControls();
			status.textContent = 'Working…';
			try {
				if (!token()) throw new Error('Enter the daemon web token in Connection settings.');
				if (operation) {
					payload = {operation: operation};
					if (operation === 'activate') {
						payload.id = document.getElementById('memory-keys-select')?.value;
						if (!payload.id) throw new Error('Select a retained key first.');
					}
					if (operation === 'import') {
						if (window.location.protocol !== 'https:') throw new Error('Key imports require HTTPS, including on loopback.');
						const file = document.getElementById('memory-keys-file')?.files?.[0];
						if (!file || file.size !== 32) throw new Error('Select a raw key file of exactly 32 bytes.');
						bytes = new Uint8Array(await file.arrayBuffer());
						if (bytes.length !== 32) throw new Error('Select a raw key file of exactly 32 bytes.');
						payload.key = btoa(String.fromCharCode(...bytes));
					}
				}
				let body;
				try {
					body = await api('/api/v1/memory-keys', payload ? {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(payload)} : undefined);
				} catch (error) {
					// Never echo an import response that could include submitted key material.
					if (operation === 'import') throw new Error('Key import failed. Check HTTPS, authentication, and the daemon key-directory configuration.');
					throw error;
				}
				renderMemoryKeys(body.memory_keys);
				status.textContent = operation ? 'Key operation completed. Retain all old keys for restore.' : 'Status refreshed.' + (window.location.protocol !== 'https:' ? ' Imports require HTTPS, including on loopback.' : '');
			} catch (error) {
				if (!operation) {
					memoryKeysState = null;
					const summary = document.getElementById('memory-keys-summary');
					if (summary) summary.textContent = 'Encryption status unavailable. Refresh to retry.';
					const select = document.getElementById('memory-keys-select');
					if (select) select.textContent = '';
				}
				status.textContent = error.message;
			} finally {
				if (bytes) bytes.fill(0);
				if (payload) delete payload.key;
				const file = document.getElementById('memory-keys-file');
				if (file && operation === 'import') file.value = '';
				memoryKeysBusy = false;
				updateMemoryKeyControls();
			}
		}
		function initMemoryKeys() {
			const panel = document.getElementById('memory-keys-panel');
			if (!panel) return;
			panel.addEventListener('toggle', () => { if (panel.open) manageMemoryKeys(); });
			for (const [id, operation] of [['refresh', undefined], ['generate', 'generate'], ['import', 'import'], ['activate', 'activate']]) {
				const button = document.getElementById('memory-keys-' + id);
				if (button) button.addEventListener('click', () => manageMemoryKeys(operation));
			}
			const select = document.getElementById('memory-keys-select');
			if (select) select.addEventListener('change', updateMemoryKeyControls);
		}
		initMemoryKeys();

		let portSession = '';
		async function closePort() {
			const id = portSession;
			portSession = '';
			const frame = document.getElementById('port-frame');
			frame.removeAttribute('src');
			frame.hidden = true;
			if (id) await api('/api/v1/vms/port?id=' + encodeURIComponent(id), {method: 'DELETE'});
			document.getElementById('port-status').textContent = 'Disconnected';
		}
		async function openPort() {
			const uid = document.getElementById('port-uid').value.trim();
			const port = document.getElementById('port-number').value.trim();
			if (!uid || !/^[0-9]+$/.test(port) || Number(port) < 1 || Number(port) > 65535) {
				throw new Error('Select a VM and enter a TCP port from 1 to 65535.');
			}
			await closePort();
			const result = await api('/api/v1/vms/port?uid=' + encodeURIComponent(uid) + '&port=' + encodeURIComponent(port), {method: 'POST'});
			portSession = result.url.split('/')[2];
			const frame = document.getElementById('port-frame');
			frame.src = result.url;
			frame.hidden = false;
			document.getElementById('port-status').textContent = 'Connected to ' + uid + ':' + port + ' (HTTP)';
			revealPanel('port-panel');
		}
		document.getElementById('port-open').addEventListener('click', () => openPort().catch(err => document.getElementById('port-status').textContent = err.message));
		document.getElementById('port-close').addEventListener('click', () => closePort().catch(err => document.getElementById('port-status').textContent = err.message));

    function fmtUptime(sec) {
      const s = Number(sec || 0);
      const h = Math.floor(s / 3600);
      const m = Math.floor((s % 3600) / 60);
      const r = s % 60;
      return String(h) + 'h ' + String(m) + 'm ' + String(r) + 's';
    }

    function bootLabel(vm) {
      if (vm.firmware) return 'firmware:' + vm.firmware;
      if (vm.kernel) return 'kernel:' + vm.kernel;
      return 'n/a';
    }

		function networkLabel(vm) {
			if (Array.isArray(vm.network_interfaces)) {
				return vm.network_interfaces.filter(Boolean).map(nic => {
					const name = nic.tap || 'n/a';
					return nic.nat ? 'nat' +
						(nic.nat_subnet ? ' ' + nic.nat_subnet : '') +
						(nic.nat_gateway ? ' gw:' + nic.nat_gateway : '') +
						(nic.nat_guest_ip || nic.guest_ip ? ' ip:' + (nic.nat_guest_ip || nic.guest_ip) : '') +
						' tap:' + name
						: 'tap ' + name + (nic.vhost || nic.vhost_net ? ' vhost' : '');
				}).join(', ') || 'none';
			}
			if (vm.nat) {
				const subnet = vm.nat_subnet || 'n/a';
				const gw = vm.nat_gateway || 'n/a';
				const gip = vm.nat_guest_ip || 'n/a';
				const tap = vm.tap || 'n/a';
				return 'nat ' + subnet + ' gw:' + gw + ' ip:' + gip + ' tap:' + tap;
			}
			if (vm.tap) {
				return 'tap ' + vm.tap + (vm.vhost_net ? ' vhost' : '');
			}
			return 'none';
		}

		function fmtBytes(n) {
			const v = Number(n || 0);
			if (v < 1024) return v.toFixed(0) + ' B';
			if (v < 1024 * 1024) return (v / 1024).toFixed(1) + ' KiB';
			if (v < 1024 * 1024 * 1024) return (v / (1024 * 1024)).toFixed(1) + ' MiB';
			return (v / (1024 * 1024 * 1024)).toFixed(1) + ' GiB';
		}

		function nicStatsLabel(vm) {
			if (!Array.isArray(vm.nics) || vm.nics.length === 0) {
				return 'n/a';
			}
			const lines = [];
			for (const nic of vm.nics) {
				if (!nic) continue;
				const name = nic.name || 'nic';
				const mode = nic.mode || 'unknown';
				const rx = (nic.rx_packets || 0) + ' pkts / ' + fmtBytes(nic.rx_bytes);
				const tx = (nic.tx_packets || 0) + ' pkts / ' + fmtBytes(nic.tx_bytes);
				lines.push(name + ' (' + mode + ') rx ' + rx + ' tx ' + tx);
			}
			return lines.length > 0 ? lines.join('<br/>') : 'n/a';
		}

		const storageSamples = new Map();

		function storageStatsView(vm) {
			const view = document.createElement('div');
			const disks = Array.isArray(vm.storage) ? vm.storage : [];
			if (disks.length === 0) {
				view.textContent = 'n/a';
				storageSamples.delete(vm.uid);
				return view;
			}
			view.style.minWidth = '260px';
			const now = performance.now();
			const previous = storageSamples.get(vm.uid);
			const elapsed = previous ? (now - previous.time) / 1000 : 0;
			disks.forEach(function(disk, index) {
				const item = document.createElement('div');
				if (index > 0) item.style.marginTop = '12px';
				const heading = document.createElement('strong');
				heading.textContent = 'Disk ' + (index + 1) + ' · ' + (disk.read_only ? 'RO' : 'RW') + ' · ' + fmtBytes(disk.capacity_bytes);
				item.appendChild(heading);
				const line = function(text) {
					const el = document.createElement('div');
					el.textContent = text;
					item.appendChild(el);
				};
				const spec = document.createElement('details');
				const summary = document.createElement('summary');
				summary.textContent = 'Backing storage';
				spec.appendChild(summary);
				const path = document.createElement('div');
				path.textContent = disk.spec || 'unknown';
				path.style.overflowWrap = 'anywhere';
				spec.appendChild(path);
				item.appendChild(spec);
				line('Read ' + fmtBytes(disk.read_bytes) + ' / ' + (disk.read_ops || 0) + ' ops');
				line('Write ' + fmtBytes(disk.write_bytes) + ' / ' + (disk.write_ops || 0) + ' ops');
				const old = previous && previous.startedAt === vm.started_at ? previous.disks[index] : null;
				if (old && old.spec === disk.spec && elapsed > 0 &&
					disk.read_bytes >= old.read_bytes && disk.write_bytes >= old.write_bytes && disk.completed_ops >= old.completed_ops) {
					line('R ' + fmtBytes((disk.read_bytes - old.read_bytes) / elapsed) + '/s · W ' +
						fmtBytes((disk.write_bytes - old.write_bytes) / elapsed) + '/s · ' +
						((disk.completed_ops - old.completed_ops) / elapsed).toFixed(1) + ' IOPS');
				} else {
					line('Throughput: sampling…');
				}
				line('Flushes ' + (disk.flush_ops || 0) + ' · Pending ' + (disk.in_flight || 0) + ' · Errors ' + (disk.errors || 0));
				const avgMS = disk.completed_ops > 0 ? Number(disk.io_time_ns || 0) / disk.completed_ops / 1e6 : 0;
				line('Latency avg ' + avgMS.toFixed(2) + ' ms · max ' + (Number(disk.max_io_time_ns || 0) / 1e6).toFixed(2) + ' ms');
				view.appendChild(item);
			});
			storageSamples.set(vm.uid, {time: now, startedAt: vm.started_at, disks: disks});
			return view;
		}

    function showCards(daemon) {
      cards.innerHTML = '';
      const items = [
        ['Daemon state', daemon.state || 'unknown'],
        ['Daemon uptime', fmtUptime(daemon.uptime_sec)],
        ['VM total', String(daemon.vm_total || 0)],
				['Global CPU', Number(daemon.host_cpu_pct || 0).toFixed(1) + '%'],
				['Daemon memory', fmtBytes(daemon.rss_bytes || 0)],
        ['Go routines', String(daemon.go_routines || 0)],
        ['Heap alloc', fmtBytes(daemon.heap_alloc_bytes || 0)],
        ['Heap objects', String(daemon.heap_objects || 0)]
      ];
      for (const item of items) {
        const d = document.createElement('div');
        d.className = 'card';
        d.innerHTML = '<div class="k">' + item[0] + '</div><div class="v">' + item[1] + '</div>';
        cards.appendChild(d);
      }
    }

		function createStatsHistory() {
			const samples = [];
			let previousDisks = new Map();
			let previousNICs = new Map();
			const number = value => Number.isFinite(Number(value)) && Number(value) >= 0 ? Number(value) : 0;
			function empty(label) {
				return {label: label, cpu: null, memory: null, read: null, write: null, iops: null, errors: null, rx: null, tx: null, rxPackets: null, txPackets: null, pending: 0, latency: null, latencyNS: 0, latencyOps: 0};
			}
			function merge(target, disk) {
				for (const key of ['read', 'write', 'iops', 'errors', 'rx', 'tx', 'rxPackets', 'txPackets']) {
					if (disk[key] !== null) target[key] = (target[key] || 0) + disk[key];
				}
				target.pending += disk.pending;
				if (disk.latency !== null) {
					target.latencyNS += disk.latencyNS;
					target.latencyOps += disk.latencyOps;
					target.latency = target.latencyOps > 0 ? target.latencyNS / target.latencyOps / 1e6 : 0;
				}
			}
			function record(daemon, vms, at) {
				if (!Number.isFinite(at) || (samples.length && at <= samples[samples.length - 1].at)) return;
				const series = new Map();
				const all = empty('Server / all VMs');
				all.cpu = number(daemon.host_cpu_pct);
				all.memory = number(daemon.rss_bytes);
				series.set('all', all);
				const nextDisks = new Map();
				const nextNICs = new Map();
				for (const vm of Array.isArray(vms) ? vms : []) {
					const vmKey = 'vm:' + vm.uid;
					const total = empty('VM ' + vm.uid);
					total.cpu = number(vm.host_cpu_pct);
					total.memory = number(vm.host_mem_bytes);
					series.set(vmKey, total);
					(Array.isArray(vm.nics) ? vm.nics : []).forEach(function(nic, index) {
						if (!nic) return;
						const key = vmKey + ':nic:' + index;
						const identity = JSON.stringify([vm.uid, vm.started_at, index, nic.name, nic.mode]);
						const old = previousNICs.get(identity);
						const point = empty('VM ' + vm.uid + ' / NIC ' + (index + 1) + ' · ' + (nic.name || 'unnamed') + ' (' + (nic.mode || 'unknown') + ')');
						point.pending = null;
						const seconds = old ? (at - old.at) / 1000 : 0;
						const fields = {rx: 'rx_bytes', tx: 'tx_bytes', rxPackets: 'rx_packets', txPackets: 'tx_packets'};
						const valid = old && seconds > 0 && Object.values(fields).every(field =>
							Number.isFinite(nic[field]) && Number.isFinite(old.nic[field]) && old.nic[field] >= 0 && nic[field] >= old.nic[field]);
						if (valid) {
							for (const [metric, field] of Object.entries(fields)) point[metric] = (nic[field] - old.nic[field]) / seconds;
						}
						nextNICs.set(identity, {at: at, nic: Object.assign({}, nic)});
						series.set(key, point);
						merge(total, point);
						merge(all, point);
					});
					(Array.isArray(vm.storage) ? vm.storage : []).forEach(function(disk, index) {
						if (!disk) return;
						const key = vmKey + ':disk:' + index;
						const identity = JSON.stringify([vm.uid, vm.started_at, index, disk.spec]);
						const old = previousDisks.get(identity);
						const point = empty('VM ' + vm.uid + ' / disk ' + (index + 1));
						point.pending = number(disk.in_flight);
						const seconds = old ? (at - old.at) / 1000 : 0;
						const fields = ['read_bytes', 'write_bytes', 'completed_ops', 'errors', 'io_time_ns'];
						const valid = old && seconds > 0 && fields.every(field =>
							Number.isFinite(Number(disk[field])) && Number.isFinite(Number(old.disk[field])) && Number(disk[field]) >= Number(old.disk[field]));
						if (valid) {
							point.read = (disk.read_bytes - old.disk.read_bytes) / seconds;
							point.write = (disk.write_bytes - old.disk.write_bytes) / seconds;
							point.iops = (disk.completed_ops - old.disk.completed_ops) / seconds;
							point.errors = (disk.errors - old.disk.errors) / seconds;
							point.latencyOps = disk.completed_ops - old.disk.completed_ops;
							point.latencyNS = disk.io_time_ns - old.disk.io_time_ns;
							point.latency = point.latencyOps > 0 ? point.latencyNS / point.latencyOps / 1e6 : 0;
						}
						nextDisks.set(identity, {at: at, disk: Object.assign({}, disk)});
						series.set(key, point);
						merge(total, point);
						merge(all, point);
					});
				}
				previousDisks = nextDisks;
				previousNICs = nextNICs;
				samples.push({at: at, series: series});
				while (samples.length > 720 || (samples.length && at - samples[0].at > 3600000)) samples.shift();
			}
			return {samples: samples, record: record};
		}

		const statsHistory = createStatsHistory();
		const statsHistoryVisibilityKey = 'kubevm_web_stats_history_visible_v1';
		let statsHistoryVisible = false;
		const historyMetrics = {
			throughput: {title: 'Storage throughput', keys: ['read', 'write'], labels: ['Read', 'Write'], format: value => fmtBytes(value) + '/s'},
			iops: {title: 'Storage IOPS', keys: ['iops'], labels: ['Completed I/O'], format: value => value.toFixed(1) + ' ops/s'},
			latency: {title: 'Storage average latency', keys: ['latency'], labels: ['Average latency'], format: value => value.toFixed(2) + ' ms'},
			pending: {title: 'Storage pending requests', keys: ['pending'], labels: ['Pending requests'], format: value => value.toFixed(0)},
			errors: {title: 'Storage errors / second', keys: ['errors'], labels: ['Failed requests'], format: value => value.toFixed(2) + '/s'},
			network: {title: 'Network throughput', keys: ['rx', 'tx'], labels: ['Receive (RX)', 'Transmit (TX)'], format: value => fmtBytes(value) + '/s'},
			packets: {title: 'Network packet rate', keys: ['rxPackets', 'txPackets'], labels: ['Receive (RX)', 'Transmit (TX)'], format: value => value.toFixed(1) + ' packets/s'},
			cpu: {title: 'Host CPU', keys: ['cpu'], labels: ['Host CPU'], format: value => value.toFixed(1) + '%'},
			memory: {title: 'Memory', keys: ['memory'], labels: ['Memory'], format: value => fmtBytes(value)}
		};

		function updateHistorySources() {
			const select = document.getElementById('stats-history-source');
			if (!select) return;
			const selected = select.value;
			const vm = dashboardVMs.find(item => item.uid === selectedSidebarVM);
			const vmKey = vm ? 'vm:' + vm.uid : null;
			const allowed = vm ? new Set([vmKey]) : null;
			if (vm) {
				for (const [field, kind] of [['storage', 'disk'], ['nics', 'nic']]) {
					(Array.isArray(vm[field]) ? vm[field] : []).forEach((item, index) => {
						if (item) allowed.add(vmKey + ':' + kind + ':' + index);
					});
				}
			}
			const sources = new Map(vm ? [[vmKey, 'VM ' + vm.uid]] : [['all', 'Server / all VMs']]);
			for (const sample of statsHistory.samples) {
				for (const [key, point] of sample.series) {
					if (!allowed || allowed.has(key)) sources.set(key, point.label);
				}
			}
			select.textContent = '';
			for (const [key, label] of sources) {
				const option = document.createElement('option');
				option.value = key;
				option.textContent = label;
				select.appendChild(option);
			}
			select.value = sources.has(selected) ? selected : vmKey || 'all';
		}

		function renderStatsHistory() {
			if (!statsHistoryVisible) return;
			const container = document.getElementById('stats-history-chart');
			const summary = document.getElementById('stats-history-summary');
			const legend = document.getElementById('stats-history-legend');
			const source = document.getElementById('stats-history-source');
			const metric = historyMetrics[document.getElementById('stats-history-metric').value] || historyMetrics.throughput;
			const windowMS = Number(document.getElementById('stats-history-window').value) * 60000;
			const end = statsHistory.samples.length ? statsHistory.samples[statsHistory.samples.length - 1].at : Date.now();
			const start = end - windowMS;
			const samples = statsHistory.samples.filter(sample => sample.at >= start);
			container.textContent = '';
			legend.textContent = '';
			const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
			svg.setAttribute('viewBox', '0 0 900 290');
			svg.setAttribute('role', 'img');
			svg.setAttribute('aria-label', metric.title + ' history for ' + source.options[source.selectedIndex].textContent);
			function element(tag, attributes, text) {
				const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
				for (const key of Object.keys(attributes)) el.setAttribute(key, String(attributes[key]));
				if (text !== undefined) el.textContent = text;
				svg.appendChild(el);
				return el;
			}
			const values = [];
			for (const sample of samples) {
				const point = sample.series.get(source.value);
				if (point) for (const key of metric.keys) if (Number.isFinite(point[key])) values.push(point[key]);
			}
			const max = Math.max(1, ...values) * 1.1;
			const x = at => 115 + (at - start) / windowMS * 765;
			const y = value => 245 - value / max * 220;
			for (let i = 0; i <= 4; i++) {
				const value = max * i / 4;
				element('line', {x1: 115, x2: 880, y1: y(value), y2: y(value), class: 'chart-grid'});
				element('text', {x: 105, y: y(value) + 4, 'text-anchor': 'end'}, metric.format(value));
			}
			for (let i = 0; i <= 2; i++) {
				const at = start + windowMS * i / 2;
				element('text', {x: x(at), y: 274, 'text-anchor': i === 2 ? 'end' : 'start'}, new Date(at).toLocaleTimeString());
			}
			const colors = ['var(--accent)', 'var(--accent-2)'];
			metric.keys.forEach(function(key, index) {
				let segment = [];
				let previousAt = null;
				function flush() {
					if (segment.length === 1) element('circle', {cx: segment[0][0], cy: segment[0][1], r: 3, fill: colors[index]});
					if (segment.length > 1) {
						const points = segment.map(point => point.join(',')).join(' ');
						element('polygon', {points: points + ' ' + segment[segment.length - 1][0] + ',245 ' + segment[0][0] + ',245', style: '--series-color: ' + colors[index], class: 'chart-area'});
						element('polyline', {points: points, stroke: colors[index], class: 'chart-series'});
					}
					segment = [];
				}
				for (const sample of samples) {
					const point = sample.series.get(source.value);
					const value = point ? point[key] : null;
					if (!Number.isFinite(value)) { flush(); previousAt = null; continue; }
					if (previousAt !== null && sample.at - previousAt > 20000) flush();
					segment.push([x(sample.at), y(value)]);
					previousAt = sample.at;
				}
				flush();
				const label = document.createElement('span');
				label.className = 'history-key';
				label.style.setProperty('--series-color', colors[index]);
				label.textContent = metric.labels[index];
				legend.appendChild(label);
			});
			if (values.length === 0) element('text', {x: 500, y: 130, 'text-anchor': 'middle'}, 'Waiting for samples for this source and metric…');
			container.appendChild(svg);
			const latestSample = samples.length ? samples[samples.length - 1].series.get(source.value) : null;
			const latest = metric.keys.map((key, index) => metric.labels[index] + ': ' +
				(latestSample && Number.isFinite(latestSample[key]) ? metric.format(latestSample[key]) : 'n/a'));
			summary.textContent = latest.join(' · ') + ' · ' + samples.length + ' samples in view';
		}

		function setStatsHistoryVisible(visible) {
			statsHistoryVisible = Boolean(visible);
			const panel = document.getElementById('stats-history');
			const button = document.getElementById('stats-history-toggle');
			panel.hidden = !statsHistoryVisible;
			button.textContent = statsHistoryVisible ? 'Hide History' : 'Show History';
			button.setAttribute('aria-expanded', String(statsHistoryVisible));
			button.classList.toggle('toggle-on', statsHistoryVisible);
			button.classList.toggle('toggle-off', !statsHistoryVisible);
			try { localStorage.setItem(statsHistoryVisibilityKey, statsHistoryVisible ? '1' : '0'); } catch (_) {}
			renderStatsHistory();
		}

		function initStatsHistory() {
			const button = document.getElementById('stats-history-toggle');
			button.addEventListener('click', () => setStatsHistoryVisible(!statsHistoryVisible));
			for (const id of ['stats-history-source', 'stats-history-metric', 'stats-history-window']) {
				document.getElementById(id).addEventListener('change', renderStatsHistory);
			}
			let visible = false;
			try { visible = localStorage.getItem(statsHistoryVisibilityKey) === '1'; } catch (_) {}
			setStatsHistoryVisible(visible);
		}

    async function stopVM(uid) {
			if (!window.confirm('Stop virtual machine ' + uid + '? Any unsaved guest work may be lost.')) return;
      statusEl.textContent = 'stopping ' + uid + '...';
      await api('/api/v1/vms/stop?uid=' + encodeURIComponent(uid), { method: 'POST' });
      statusEl.textContent = 'stopped ' + uid;
      await refresh();
    }

		async function deleteVM(uid) {
			if (!window.confirm('Permanently delete stopped VM ' + uid + ' and its managed CoW overlays? Guest changes in those overlays will be lost. Base images, external disks, snapshots and templates are preserved.')) return;
			statusEl.textContent = 'deleting ' + uid + '...';
			await api('/api/v1/vms/delete?uid=' + encodeURIComponent(uid), { method: 'DELETE' });
			await refresh();
			statusEl.textContent = 'deleted ' + uid;
		}

		async function pauseVM(uid, toDisk = false, wakeOnNetwork = false, noEncryption = false) {
			const payload = { to_disk: toDisk, wake_on_network: wakeOnNetwork };
			if (toDisk && noEncryption === true) {
				if (!window.confirm('Write RAM for ' + uid + ' to disk WITHOUT encryption? Memory may contain credentials. Secret-injected protected VMs reject plaintext writes.')) return;
				payload.no_encryption = true;
			}
      statusEl.textContent = 'pausing ' + uid + '...';
      await api('/api/v1/vms/pause?uid=' + encodeURIComponent(uid), {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify(payload)
      });
			clearMemoryEncryptionChoices(uid);
      statusEl.textContent = 'paused ' + uid;
      await refresh();
    }

    async function resumeVM(uid) {
      statusEl.textContent = 'resuming ' + uid + '...';
      await api('/api/v1/vms/resume?uid=' + encodeURIComponent(uid), { method: 'POST' });
	clearMemoryEncryptionChoices(uid);
      statusEl.textContent = 'resumed ' + uid;
      await refresh();
    }

	async function saveVM(uid, noEncryption = false) {
      const path = window.prompt('Snapshot path for ' + uid + ':', '/tmp/kube-vm/' + uid + '.snap');
      if (!path) {
        return;
      }
	const options = { method: 'POST' };
	if (noEncryption === true) {
	  if (!window.confirm('Save memory for ' + uid + ' WITHOUT encryption? The checkpoint may contain credentials and has no cryptographic authentication. Secret-injected protected VMs reject plaintext writes.')) return;
	  options.headers = { 'Content-Type': 'application/json' };
	  options.body = JSON.stringify({ no_encryption: true });
	}
	statusEl.textContent = 'saving CPU, memory, and disks for ' + uid + ' (VM pauses during capture)...';
	await api('/api/v1/vms/save?uid=' + encodeURIComponent(uid) + '&path=' + encodeURIComponent(path), options);
	clearMemoryEncryptionChoices(uid);
	statusEl.textContent = 'saved ' + uid + ' to ' + path + ' with a sibling storage directory. Move both together; inspect the checkpoint for its directory name.';
      await refresh();
    }

	async function restoreVM(uid, noEncryption = false) {
      const path = window.prompt('Snapshot path for ' + uid + ':', '/tmp/kube-vm/' + uid + '.snap');
      if (!path) {
        return;
      }
			const options = { method: 'POST' };
			const warning = noEncryption === true
				? ' Read PLAINTEXT snapshot input only, without cryptographic authentication. Encrypted input is rejected, not decrypted or bypassed. Protected VMs reject plaintext. Future memory writes keep the daemon encryption policy.'
				: '';
			if (!window.confirm('Replace ' + uid + ' with this checkpoint? The current VM will stop, changes since the checkpoint will not be restored, and consoles must reconnect.' + warning)) return;
			if (noEncryption === true) {
				options.headers = { 'Content-Type': 'application/json' };
				options.body = JSON.stringify({ no_encryption: true });
			}
      statusEl.textContent = 'restoring ' + uid + '...';
			await api('/api/v1/vms/restore?uid=' + encodeURIComponent(uid) + '&path=' + encodeURIComponent(path), options);
			clearMemoryEncryptionChoices(uid);
      statusEl.textContent = 'restored ' + uid + ' from ' + path;
			if (consoleUID.value.trim() === uid && consoleSessionID) {
				try { await closeConsole(); } catch (_) {}
				consoleStatus.textContent = 'VM restored. Open Console to reconnect.';
			}
      await refresh();
    }

		let switchPorts = [];
		let selectedSwitchPort = null;
		let switchLoaded = false;
		let switchBusy = false;
		let switchLoading = null;

		function switchNICs() {
			return dashboardVMs.flatMap(vm => (vm.network_interfaces || []).map((nic, index) => ({vm, nic, index})))
				.filter(item => item.nic.tap && !item.nic.nat);
		}

		function switchPortOwner(port) {
			return switchNICs().find(item => item.nic.tap === port.interface &&
				(!item.nic.mac || item.nic.mac.toLowerCase() === port.mac.toLowerCase()));
		}

		function updateSwitchSelection() {
			const select = document.getElementById('switch-vm-nic');
			const input = document.getElementById('switch-guest-mac');
			const target = select.value ? JSON.parse(select.value) : null;
			const nic = target ? switchNICs().find(item => item.vm.uid === target.uid && item.index === target.nic_index)?.nic : null;
			if (input.getAttribute('data-target') !== select.value) {
				input.value = nic?.mac || '';
				input.setAttribute('data-target', select.value);
			}
			input.readOnly = !!nic?.mac;
			input.disabled = select.disabled || !nic;
			document.getElementById('switch-add').disabled = input.disabled || !input.value.trim();
		}

		function renderSwitchDetails() {
			const details = document.getElementById('switch-details');
			details.textContent = '';
			const port = switchPorts.find(item => item.id === selectedSwitchPort);
			const owner = port ? switchPortOwner(port) : null;
			const fields = port ? [
				['VM name / UID', owner ? owner.vm.uid : 'Not managed by this daemon'],
				['Port ID', port.id], ['Guest MAC', port.mac], ['TAP / interface', port.interface],
				['Interface index', port.ifindex], ['Status', port.cleanup_pending ? 'Cleanup pending — retry disconnect' : 'Connected'],
			] : [['Port', 'Unassigned logical port']];
			const head = uiElement('thead'), body = uiElement('tbody');
			const headings = uiElement('tr'), values = uiElement('tr');
			for (const [label, value] of fields) {
				const heading = uiElement('th', '', label);
				heading.setAttribute('scope', 'col');
				headings.appendChild(heading);
				values.appendChild(uiElement('td', '', value));
			}
			head.appendChild(headings);
			body.appendChild(values);
			details.appendChild(head);
			details.appendChild(body);
			document.getElementById('switch-remove').disabled = !switchLoaded || switchBusy || !owner;
			for (const node of document.querySelectorAll('.switch-port')) {
				node.classList.toggle('selected', node.getAttribute('data-port') === selectedSwitchPort);
			}
		}

		function renderSwitch() {
			const focusedPort = document.activeElement?.classList.contains('switch-port') ? document.activeElement.getAttribute('data-port') : null;
			const container = document.getElementById('switch-ports');
			container.textContent = '';
			const select = document.getElementById('switch-vm-nic');
			const previous = select.value;
			select.textContent = '';
			const prompt = uiElement('option', '', 'Choose a VM TAP interface');
			prompt.value = '';
			select.appendChild(prompt);
			for (const {vm, nic, index} of switchNICs()) {
				if (!['running', 'idle', 'paused'].includes(vm.state)) continue;
				if (switchPorts.some(port => port.interface === nic.tap || (nic.mac && port.mac.toLowerCase() === nic.mac.toLowerCase()))) continue;
				const option = uiElement('option', '', vm.uid + ' · ' + nic.tap + ' · ' + (nic.mac || 'Enter guest MAC'));
				option.value = JSON.stringify({uid: vm.uid, nic_index: index});
				select.appendChild(option);
			}
			select.value = Array.from(select.options).some(option => option.value === previous && !option.disabled) ? previous : '';
			select.disabled = !switchEnabled || !switchLoaded || switchBusy;
			updateSwitchSelection();
			document.getElementById('switch-refresh').disabled = !switchEnabled || switchBusy;
			if (!switchLoaded) {
				selectedSwitchPort = null;
				renderSwitchDetails();
				return;
			}
			if (!switchPorts.some(port => port.id === selectedSwitchPort)) selectedSwitchPort = switchPorts[0]?.id || null;
			const count = Math.max(32, Math.ceil(switchPorts.length / 8) * 8);
			const diagram = uiElement('div', 'switch-diagram');
			diagram.setAttribute('role', 'group');
			diagram.setAttribute('aria-label', 'Logical network switch with ' + count + ' ports');
			const model = uiElement('div', 'switch-model');
			for (const surface of ['switch-top', 'switch-side']) {
				const node = uiElement('div', 'switch-chassis ' + surface);
				node.setAttribute('aria-hidden', 'true');
				model.appendChild(node);
			}
			const face = uiElement('div', 'switch-chassis switch-front');
			const heading = uiElement('div', 'switch-label');
			heading.appendChild(uiElement('span', '', 'kube-vm-switch'));
			heading.appendChild(uiElement('span', 'switch-port-count', switchPorts.length + ' registered'));
			face.appendChild(heading);
			const content = uiElement('div', 'switch-front-content');
			const lights = uiElement('div', 'switch-status-lights');
			lights.setAttribute('aria-hidden', 'true');
			lights.appendChild(uiElement('span', 'switch-power'));
			const leds = uiElement('div', 'switch-led-grid');
			lights.appendChild(leds);
			content.appendChild(lights);
			const banks = uiElement('div', 'switch-port-banks');
			banks.setAttribute('role', 'group');
			banks.setAttribute('aria-label', 'VM network ports');
			content.appendChild(banks);
			let bank;
			for (let index = 0; index < count; index++) {
				if (index % 8 === 0) {
					bank = uiElement('div', 'switch-bank');
					bank.setAttribute('role', 'group');
					bank.setAttribute('aria-label', 'Ports ' + (index + 1) + '–' + (index + 8));
					banks.appendChild(bank);
				}
				const port = switchPorts[index];
				const owner = port ? switchPortOwner(port) : null;
				const label = 'Port ' + (index + 1) + (port ? ': ' + (owner ? owner.vm.uid : port.id) + ', MAC ' + port.mac + ', TAP ' + port.interface + (port.cleanup_pending ? ', cleanup pending' : '') : ': unassigned');
				if (index < 32) leds.appendChild(uiElement('span', 'switch-led' + (port ? ' connected' : '') + (port?.cleanup_pending ? ' pending' : '')));
				const group = uiElement('button', 'switch-port' + (port ? ' connected' : '') + (port?.cleanup_pending ? ' pending' : ''));
				group.type = 'button';
				group.setAttribute('aria-label', label);
				group.setAttribute('title', label);
				group.setAttribute('data-port', port ? port.id : '');
				const jack = uiElement('span', 'switch-jack');
				jack.setAttribute('aria-hidden', 'true');
				group.appendChild(jack);
				group.appendChild(uiElement('span', 'switch-port-number', String(index + 1).padStart(2, '0')));
				const inspect = () => { selectedSwitchPort = port ? port.id : null; renderSwitchDetails(); };
				for (const event of ['focus', 'click']) group.addEventListener(event, inspect);
				group.addEventListener('mouseenter', () => {
					if (document.activeElement?.classList.contains('switch-port') && document.activeElement !== group) return;
					inspect();
				});
				bank.appendChild(group);
			}
			face.appendChild(content);
			model.appendChild(face);
			diagram.appendChild(model);
			container.appendChild(diagram);
			renderSwitchDetails();
			if (focusedPort !== null) {
				const focused = Array.from(container.querySelectorAll('.switch-port')).find(node => node.getAttribute('data-port') === focusedPort);
				if (focused) focused.focus({preventScroll: true});
				else document.getElementById('switch-refresh').focus({preventScroll: true});
			}
		}

		function switchError(err) {
			switchLoaded = false;
			switchPorts = [];
			document.getElementById('switch-status').textContent = 'Switch unavailable: ' + err.message;
			renderSwitch();
		}

		async function refreshSwitch() {
			if (!switchEnabled) {
				switchError(new Error('configure kube_vm.switch_socket (or --switch-socket) and a VM web token, then restart the server.'));
				return;
			}
			if (switchLoading) return switchLoading;
			switchLoading = (async () => {
				const body = await api('/api/v1/switch/ports');
				switchPorts = body.ports;
				switchLoaded = true;
				switchPorts.sort((a, b) => a.id.localeCompare(b.id));
				document.getElementById('switch-status').textContent = switchPorts.length + ' registered ports · Updated ' + new Date().toLocaleTimeString();
				renderSwitch();
			})();
			try { await switchLoading; }
			finally { switchLoading = null; }
		}

		async function changeSwitchPort(connected) {
			if (switchBusy || !switchLoaded) return;
			const port = switchPorts.find(item => item.id === selectedSwitchPort);
			const owner = port ? switchPortOwner(port) : null;
			const value = document.getElementById('switch-vm-nic').value;
			const target = connected ? (value ? JSON.parse(value) : null) : (owner ? {uid: owner.vm.uid, nic_index: owner.index} : null);
			if (!target) throw new Error('Choose an eligible VM TAP interface.');
			if (connected) target.guest_mac = document.getElementById('switch-guest-mac').value.trim();
			switchBusy = true;
			renderSwitch();
			try {
				if (switchLoading) await switchLoading;
				await api('/api/v1/switch/ports', {method: connected ? 'POST' : 'DELETE', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(target)});
				await refresh();
				await refreshSwitch();
			} finally {
				switchBusy = false;
				renderSwitch();
			}
		}

		function initSwitch() {
			document.getElementById('switch-panel').addEventListener('toggle', function() {
				if (this.open) refreshSwitch().catch(switchError);
			});
			document.getElementById('switch-refresh').addEventListener('click', () => refreshSwitch().catch(switchError));
			document.getElementById('switch-vm-nic').addEventListener('change', updateSwitchSelection);
			document.getElementById('switch-guest-mac').addEventListener('input', updateSwitchSelection);
			document.getElementById('switch-connect').addEventListener('submit', event => {
				event.preventDefault();
				changeSwitchPort(true).catch(switchError);
			});
			document.getElementById('switch-remove').addEventListener('click', () => changeSwitchPort(false).catch(switchError));
		}

		let dashboardVMs = [];
		let selectedSidebarVM = null;
		const expandedVMs = new Set();
		const networkWakeVMs = new Set();
		// Temporary action choices only: never saved in browser storage or VM configs.
		const plaintextMemoryWriteVMs = new Set();
		const plaintextSnapshotInputVMs = new Set();

		function clearMemoryEncryptionChoices(uid) {
			plaintextMemoryWriteVMs.delete(uid);
			plaintextSnapshotInputVMs.delete(uid);
		}

		function uiElement(tag, className, text) {
			const element = document.createElement(tag);
			if (className) element.className = className;
			if (text !== undefined) element.textContent = String(text);
			return element;
		}

		function revealPanel(id) {
			document.querySelector('.wrap').classList.toggle('automation-view', id === 'automation-panel');
			if (selectedSidebarVM !== null && !['machines-panel', 'console-panel', 'statistics-panel', 'instance-configuration-panel'].includes(id)) {
				showAllInstances();
			}
			const panel = document.getElementById(id);
			if (!panel) return;
			if (panel.tagName === 'DETAILS') panel.open = true;
			if (id === 'saved-configurations') setSavedConfigsVisible(true);
			panel.scrollIntoView({behavior: 'smooth', block: 'start'});
			const target = panel.querySelector('summary, input, button, select');
			if (target) target.focus({preventScroll: true});
		}

		function renderVMStatistics() {
			const select = document.getElementById('statistics-vm');
			const container = document.getElementById('vm-statistics');
			container.textContent = '';
			const vm = dashboardVMs.find(item => item.uid === select.value);
			if (!vm) {
				container.appendChild(uiElement('p', 'section-note', 'Choose a VM to explore CPU, memory, network, and disk activity.'));
				return;
			}
			function section(title) {
				const node = uiElement('section', 'metric-section');
				node.appendChild(uiElement('h3', '', title));
				container.appendChild(node);
				return node;
			}
			const resources = section('Host resources');
			resources.appendChild(uiElement('p', 'mono', 'CPU ' + Number(vm.host_cpu_pct || 0).toFixed(1) + '% · ' + Number(vm.host_cpu_sec || 0).toFixed(2) + ' CPU seconds'));
			resources.appendChild(uiElement('p', 'mono', 'Assigned memory ' + fmtBytes(vm.host_mem_bytes)));
			const balloon = vm.memory_balloon;
			if (balloon && balloon.enabled) {
				resources.appendChild(uiElement('p', 'mono', memoryBalloonState(balloon)));
				resources.appendChild(uiElement('p', 'mono', 'Floor ' + fmtBytes(balloon.min_memory) + ' · Target ' + fmtBytes(balloon.target_memory) + ' · Actual ' + fmtBytes(balloon.actual_memory) + ' · Guest available ' + fmtBytes(balloon.available_memory)));
				resources.appendChild(uiElement('p', 'section-note', 'Guest stats updated: ' + (balloon.stats_updated_at ? new Date(balloon.stats_updated_at).toLocaleString() : 'unavailable') + '. Targets are asynchronous, not guaranteed capacity.'));
				if (balloon.error) resources.appendChild(uiElement('p', 'error-text', balloon.error));
			}
			resources.appendChild(uiElement('p', 'mono', 'Uptime ' + fmtUptime(vm.uptime_sec)));
			const network = section('Network activity');
			const nics = Array.isArray(vm.nics) ? vm.nics : [];
			if (!nics.length) network.appendChild(uiElement('p', '', 'No network counters available.'));
			for (const [index, nic] of nics.entries()) {
				if (!nic) continue;
				network.appendChild(uiElement('p', 'mono', (nic.name || 'NIC') + ' · ' + (nic.mode || 'unknown')));
				network.appendChild(uiElement('p', 'mono', 'RX ' + fmtBytes(nic.rx_bytes) + ' / ' + (nic.rx_packets || 0) + ' packets'));
				network.appendChild(uiElement('p', 'mono', 'TX ' + fmtBytes(nic.tx_bytes) + ' / ' + (nic.tx_packets || 0) + ' packets'));
				const point = latestNetworkPoint('vm:' + vm.uid + ':nic:' + index);
				network.appendChild(uiElement('p', 'mono', networkRateText(point)));
				if (point && Number.isFinite(point.rxPackets) && Number.isFinite(point.txPackets)) {
					network.appendChild(uiElement('p', 'mono', 'RX ' + point.rxPackets.toFixed(1) + ' packets/s · TX ' + point.txPackets.toFixed(1) + ' packets/s'));
				}
			}
			const storage = section('Storage activity');
			storage.appendChild(storageStatsView(vm));
		}

		function updateVMStatisticsOptions() {
			const select = document.getElementById('statistics-vm');
			const selected = select.value;
			select.textContent = '';
			if (selectedSidebarVM === null) {
				const placeholder = uiElement('option', '', 'Select a VM for detailed statistics');
				placeholder.value = '';
				select.appendChild(placeholder);
			}
			for (const vm of dashboardVMs.filter(vm => selectedSidebarVM === null || vm.uid === selectedSidebarVM)) {
				const option = uiElement('option', '', vm.uid + ' · ' + vm.state);
				option.value = vm.uid;
				select.appendChild(option);
			}
			select.value = selectedSidebarVM !== null ? selectedSidebarVM : dashboardVMs.some(vm => vm.uid === selected) ? selected : '';
		}

		function openVMStatistics(uid, metric) {
			revealPanel('statistics-panel');
			document.getElementById('statistics-vm').value = uid;
			renderVMStatistics();
			const source = document.getElementById('stats-history-source');
			if (Array.from(source.options).some(option => option.value === 'vm:' + uid)) source.value = 'vm:' + uid;
			if (metric) document.getElementById('stats-history-metric').value = metric;
			setStatsHistoryVisible(true);
		}

		function latestNetworkPoint(key) {
			const latest = statsHistory.samples[statsHistory.samples.length - 1];
			return latest ? latest.series.get(key) : null;
		}

		function networkRateText(point) {
			return point && Number.isFinite(point.rx) && Number.isFinite(point.tx)
				? 'RX ' + fmtBytes(point.rx) + '/s · TX ' + fmtBytes(point.tx) + '/s'
				: 'Rates: sampling…';
		}

		function memoryBalloonState(balloon, now = Date.now()) {
			if (!balloon?.enabled) return 'Memory balancing disabled';
			if (balloon.error) return 'Memory balancing: suspended — ' + balloon.error;
			if (!balloon.ready) return 'Memory balancing: waiting for guest driver';
			const age = now - Date.parse(balloon.stats_updated_at);
			if (!Number.isFinite(age) || age < 0 || age >= 15000) return 'Memory balancing: stale guest stats; balancing suspended';
			return 'Memory balancing: ready';
		}

		function createVMCard(vm, detail = false) {
			const card = uiElement(detail ? 'div' : 'article', detail ? 'instance-details' : 'vm-card');
			card.setAttribute('data-instance', vm.uid);
			card.tabIndex = -1;
			if (!detail) {
				const heading = uiElement('div', 'card-heading');
				heading.appendChild(uiElement('h3', 'mono', vm.uid));
				const state = vmState(vm);
				heading.appendChild(uiElement('span', 'state ' + state, state));
				card.appendChild(heading);
			}
			const resources = uiElement(detail ? 'dl' : 'div', detail ? 'instance-resources' : 'vm-resources');
			for (const [label, value] of [['vCPU', vm.num_cpu || 0], ['Memory', fmtBytes(Number(vm.mem_mib || 0) * 1024 * 1024)], ['Uptime', fmtUptime(vm.uptime_sec)]]) {
				if (detail) {
					const field = uiElement('div');
					field.appendChild(uiElement('dt', '', label));
					field.appendChild(uiElement('dd', '', value));
					resources.appendChild(field);
				} else {
					resources.appendChild(uiElement('span', '', label === 'vCPU' ? value + ' vCPU' : label === 'Memory' ? value + ' RAM' : value));
				}
			}
			card.appendChild(resources);
			if (vm.memory_balloon?.enabled) {
				card.appendChild(uiElement('p', 'section-note', memoryBalloonState(vm.memory_balloon)));
			}
			if (!detail) card.appendChild(uiElement('div', 'vm-network', networkLabel(vm) === 'none' ? 'No network attached' : 'Network · ' + networkLabel(vm)));
			const actions = uiElement('div', 'actions');
			function button(parent, label, name, callback, className) {
				const node = uiElement('button', className || 'ghost', label);
				node.type = 'button';
				node.disabled = name === 'delete' ? vm.state !== 'stopped' : vm.state === 'stopped' && !['statistics', 'network', 'refresh'].includes(name);
				node.setAttribute('data-vm', vm.uid);
				node.setAttribute('data-action', name);
				node.setAttribute('aria-label', label + ' · ' + vm.uid);
				node.addEventListener('click', () => Promise.resolve().then(callback).catch(err => statusEl.textContent = err.message));
				parent.appendChild(node);
				return node;
			}
			const nics = (Array.isArray(vm.nics) ? vm.nics : []).filter(Boolean);
			if (!detail && nics.length) {
				const traffic = uiElement('div', 'vm-traffic');
				const bytes = field => nics.reduce((sum, nic) => sum + (Number.isFinite(nic[field]) && nic[field] >= 0 ? nic[field] : 0), 0);
				traffic.appendChild(uiElement('div', 'mono', 'Network totals · RX ' + fmtBytes(bytes('rx_bytes')) + ' · TX ' + fmtBytes(bytes('tx_bytes'))));
				const link = button(traffic, networkRateText(latestNetworkPoint('vm:' + vm.uid)), 'network', () => openVMStatistics(vm.uid, 'network'), 'traffic-link');
				link.setAttribute('aria-label', 'Network statistics · ' + vm.uid);
				link.title = 'View network throughput graph';
				card.appendChild(traffic);
			}
			button(actions, 'Console', 'console', () => { consoleUID.value = vm.uid; return openConsole(); }, 'primary');
			if (vm.nat_guest_ip && ['running', 'idle'].includes(vm.state)) {
				button(actions, 'Web port', 'port', () => {
					document.getElementById('port-uid').value = vm.uid;
					revealPanel('port-panel');
					document.getElementById('port-number').focus();
				});
			}
			button(actions, 'Statistics', 'statistics', () => openVMStatistics(vm.uid));
			if (vm.state === 'stopped') button(actions, 'Delete VM', 'delete', () => deleteVM(vm.uid), 'danger');
			card.appendChild(actions);
			const more = detail ? card : uiElement('details', 'vm-more');
			if (!detail) {
				more.open = expandedVMs.has(vm.uid);
				const moreSummary = uiElement('summary', '', 'Details & actions');
				moreSummary.setAttribute('data-vm', vm.uid);
				moreSummary.setAttribute('data-action', 'details');
				more.appendChild(moreSummary);
				more.addEventListener('toggle', () => more.open ? expandedVMs.add(vm.uid) : expandedVMs.delete(vm.uid));
				const details = uiElement('dl');
				for (const [label, value] of [['Boot image', bootLabel(vm)], ['Networking', networkLabel(vm)], ['Disks', blockValueToList(vm.block).join(', ') || vm.iso || 'None'], ['Last error', vm.last_error || 'None']]) {
					details.appendChild(uiElement('dt', '', label));
					details.appendChild(uiElement('dd', 'mono', value));
				}
				more.appendChild(details);
			}
			const extra = detail ? actions : uiElement('div', 'actions');
			button(extra, 'Idle policy: pause ' + (vm.activity_timeout || '0s') + ', disk ' + (vm.activity_disk_timeout || '0s') + ', wake ' + (vm.wake_on_network !== false ? 'on' : 'off'), 'activity-timeout', async () => {
				const timeout = prompt('Pause after this idle duration (e.g. 5m; 0 disables). Idle means below 1% host CPU and no NIC traffic.', vm.activity_timeout || '0');
				if (timeout === null) return;
				const diskTimeout = prompt('Total idle duration before spilling RAM to disk (e.g. 15m; 0 disables). Must exceed a nonzero pause timeout.', vm.activity_disk_timeout || '0');
				if (diskTimeout === null) return;
				const wake = confirm('Enable automatic wake on incoming network traffic? Cancel selects manual Resume.');
				await api('/api/v1/vms/activity-timeout', {
					method: 'POST', headers: {'Content-Type': 'application/json'},
					body: JSON.stringify({uid: vm.uid, activity_timeout: timeout.trim(), activity_disk_timeout: diskTimeout.trim(), wake_on_network: wake})
				});
				statusEl.textContent = 'activity timeout updated for ' + vm.uid;
				await refresh();
			});
			const wakeLabel = uiElement('label');
			const wake = uiElement('input');
			wake.type = 'checkbox';
			wake.checked = networkWakeVMs.has(vm.uid);
			wake.setAttribute('data-vm', vm.uid);
			wake.setAttribute('data-action', 'wake-on-network');
			wake.addEventListener('change', () => wake.checked ? networkWakeVMs.add(vm.uid) : networkWakeVMs.delete(vm.uid));
			wakeLabel.appendChild(wake);
			wakeLabel.appendChild(uiElement('span', '', 'Wake on network activity (optional)'));
			more.appendChild(wakeLabel);
			function encryptionCheckbox(text, action, choices) {
				const label = uiElement('label');
				const input = uiElement('input');
				input.type = 'checkbox';
				input.checked = !choices.has(vm.uid);
				input.disabled = vm.state === 'stopped';
				input.setAttribute('data-vm', vm.uid);
				input.setAttribute('data-action', action);
				input.addEventListener('change', () => input.checked ? choices.delete(vm.uid) : choices.add(vm.uid));
				label.appendChild(input);
				label.appendChild(uiElement('span', '', text));
				more.appendChild(label);
			}
			encryptionCheckbox('Encrypt memory writes (Pause to disk / Save snapshot)', 'encrypt-memory-writes', plaintextMemoryWriteVMs);
			encryptionCheckbox('Encrypted snapshot input (Restore snapshot)', 'encrypted-snapshot-input', plaintextSnapshotInputVMs);
			more.appendChild(uiElement('p', 'section-note', 'Uncheck only for a confirmed plaintext action. Restore input does not change future writes. Automatic idle spills remain encrypted under the default policy. Secret-injected protected VMs reject plaintext; live VSock/vhost-net checkpoints remain unsupported. Choices reset after a successful memory action or Resume, or VM removal; never stored.'));
			button(extra, 'Pause', 'pause', () => pauseVM(vm.uid, false, networkWakeVMs.has(vm.uid))).title = 'Stop CPUs and retain RAM in memory';
			button(extra, 'Pause to disk', 'pause-to-disk', () => pauseVM(vm.uid, true, networkWakeVMs.has(vm.uid), plaintextMemoryWriteVMs.has(vm.uid))).title = 'Stop CPUs, spill RAM to a private disk file, and release resident pages';
			button(extra, 'Resume', 'resume', () => resumeVM(vm.uid)).disabled = vm.state !== 'paused';
			button(extra, 'Save snapshot', 'save', () => saveVM(vm.uid, plaintextMemoryWriteVMs.has(vm.uid)));
			button(extra, 'Restore snapshot', 'restore', () => restoreVM(vm.uid, plaintextSnapshotInputVMs.has(vm.uid)));
			button(extra, 'Stop VM', 'stop', () => stopVM(vm.uid), 'danger');
			if (detail) {
				button(extra, 'Refresh', 'refresh', () => refresh());
			} else {
				more.appendChild(extra);
				card.appendChild(more);
			}
			return card;
		}

		function vmState(vm) {
			return ['running', 'idle', 'paused', 'stopped'].includes(vm.state) ? vm.state : 'unknown';
		}

		function renderInstanceLayout() {
			const vm = dashboardVMs.find(item => item.uid === selectedSidebarVM);
			const detail = !!vm;
			document.querySelector('.wrap').classList.toggle('instance-view', detail);
			document.getElementById('workspace-title').textContent = vm ? vm.uid : 'kube-vm';
			document.getElementById('workspace-eyebrow').textContent = detail ? 'Instance workspace' : 'Virtual machine workspace';
			document.getElementById('all-instances').hidden = !detail;
			document.getElementById('fleet-summary').hidden = detail;
			document.getElementById('machines-panel-head').hidden = detail;
			document.getElementById('machines-heading').textContent = detail ? 'VM details' : 'Virtual machines';
			document.getElementById('console-description').textContent = detail ? 'Terminal for ' + vm.uid + '. Open Console to connect.' : 'Connect to a machine or share a dedicated terminal window. Collapse without disconnecting.';
			document.getElementById('statistics-heading').textContent = detail ? 'Instance statistics' : 'Statistics explorer';
			document.getElementById('statistics-description').textContent = detail ? 'CPU, memory, network, storage, and history for ' + vm.uid : 'Server health, VM resources, network traffic, storage I/O, and historical graphs';
			for (const id of ['launch-panel', 'automation-panel', 'saved-configurations', 'connection-settings', 'port-panel', 'switch-panel', 'memory-keys-panel', 'cards']) {
				const panel = document.getElementById(id);
				if (panel) panel.hidden = detail;
			}
			document.getElementById('statistics-vm').closest('.field').hidden = detail;
			document.getElementById('instance-configuration-panel').hidden = !detail;
			consoleUID.readOnly = detail;
			document.getElementById('console-open').disabled = detail && vm.state === 'stopped';
			const config = document.getElementById('instance-configuration');
			config.textContent = '';
			if (!vm) return;
			const interfaces = Array.isArray(vm.network_interfaces) ? vm.network_interfaces : [];
			const fields = [
				['Machine ID', vm.uid], ['State', vmState(vm)], ['Virtual CPUs', vm.num_cpu],
				['Memory', fmtBytes(Number(vm.mem_mib || 0) * 1024 * 1024)],
				['Kernel', vm.kernel], ['Initial RAM disk', vm.initrd], ['Firmware', vm.firmware],
				['ISO image', vm.iso], ['Kernel command line', vm.cmdline],
				['Block devices', blockValueToList(vm.block).join('\n')],
				['Networking', networkLabel(vm)],
				['Network interfaces', interfaces.map((nic, index) =>
					'NIC ' + (index + 1) + ': ' + (nic.nat ? 'NAT' : nic.tap ? 'TAP ' + nic.tap : 'Disconnected') +
					(nic.mac ? ' · MAC ' + nic.mac : '') + (nic.vhost ? ' · vhost' : '') +
					(nic.switch ? ' · switch' : '') + (nic.nat_guest_ip ? ' · IP ' + nic.nat_guest_ip : '')).join('\n')],
				['Guest IP', vm.nat_guest_ip], ['Guest vsock CID', vm.vsock_cid], ['Guest vsock proxy port', vm.vsock_port],
				['Started at', vm.started_at], ['Last error', vm.last_error]
			];
			for (const [label, value] of fields) {
				const field = uiElement('div');
				field.appendChild(uiElement('dt', '', label));
				field.appendChild(uiElement('dd', 'mono', value === undefined || value === null || value === '' ? 'Not configured' : value));
				config.appendChild(field);
			}
		}

		function openInstance(uid) {
			const vm = dashboardVMs.find(item => item.uid === uid);
			if (!vm) {
				statusEl.textContent = 'Instance ' + uid + ' is no longer available.';
				return;
			}
			if (consoleSessionUID !== uid || consoleUID.value.trim() !== uid) {
				closeConsole().catch(err => consoleStatus.textContent = 'Console disconnect failed: ' + err.message);
				if (term) term.reset();
				document.getElementById('console-fallback-input').value = '';
				consoleStatus.textContent = 'Open Console to connect to ' + uid + '.';
			}
			consoleUID.value = uid;
			selectedSidebarVM = uid;
			showRows(dashboardVMs);
			for (const link of document.getElementById('instance-tree').querySelectorAll('[data-vm]')) {
				if (link.getAttribute('data-vm') === uid) selectSidebarItem(link);
			}
			document.getElementById('console-panel').open = true;
			document.getElementById('statistics-panel').open = true;
			renderVMStatistics();
			setStatsHistoryVisible(true);
			const card = rows.children[0];
			card.scrollIntoView({behavior: 'smooth', block: 'start'});
			card.focus({preventScroll: true});
			if (term && typeof term.fit === 'function') term.fit();
		}

		function showAllInstances() {
			selectSidebarItem(document.getElementById('instances-nav'));
			showRows(dashboardVMs);
			renderStatsHistory();
		}

		function renderInstanceTree() {
			const tree = document.getElementById('instance-tree');
			tree.textContent = '';
			if (!dashboardVMs.length) tree.appendChild(uiElement('li', 'instance-empty', 'No instances'));
			for (const vm of dashboardVMs) {
				const item = uiElement('li');
				const link = uiElement('button', 'instance-link');
				link.type = 'button';
				link.setAttribute('data-vm', vm.uid);
				link.setAttribute('data-action', 'instance');
				link.title = vm.uid;
				link.appendChild(uiElement('span', 'instance-name mono', vm.uid));
				const state = vmState(vm);
				link.appendChild(uiElement('span', 'state ' + state, state));
				if (selectedSidebarVM === vm.uid) {
					link.classList.add('active');
					link.setAttribute('aria-current', 'true');
				}
				link.addEventListener('click', () => {
					openInstance(vm.uid);
				});
				item.appendChild(link);
				tree.appendChild(item);
			}
		}

		function showRows(vms) {
			dashboardVMs = Array.isArray(vms) ? vms : [];
			const active = document.activeElement;
			const focusVM = active && active.getAttribute('data-vm');
			const focusAction = active && active.getAttribute('data-action');
			const focusInstance = active && active.getAttribute('data-instance');
			rows.textContent = '';
			const present = new Set(dashboardVMs.map(vm => vm.uid));
			for (const uid of storageSamples.keys()) if (!present.has(uid)) storageSamples.delete(uid);
			for (const uid of expandedVMs) if (!present.has(uid)) expandedVMs.delete(uid);
			for (const uid of networkWakeVMs) if (!present.has(uid)) networkWakeVMs.delete(uid);
			for (const uid of plaintextMemoryWriteVMs) if (!present.has(uid)) plaintextMemoryWriteVMs.delete(uid);
			for (const uid of plaintextSnapshotInputVMs) if (!present.has(uid)) plaintextSnapshotInputVMs.delete(uid);
			if (selectedSidebarVM !== null && !present.has(selectedSidebarVM)) {
				statusEl.textContent = 'Instance ' + selectedSidebarVM + ' is no longer available. Showing all instances.';
				selectSidebarItem(document.getElementById('instances-nav'));
			}
			if (!dashboardVMs.length) {
				const empty = uiElement('div', 'empty-state');
				empty.appendChild(uiElement('strong', '', 'Your next machine starts here'));
				empty.appendChild(uiElement('p', '', 'Create a new virtual machine or reuse a configuration from your library.'));
				const create = uiElement('button', 'primary', '+ Create a VM');
				create.type = 'button';
				create.addEventListener('click', () => revealPanel('launch-panel'));
				empty.appendChild(create);
				rows.appendChild(empty);
			}
			for (const vm of dashboardVMs.filter(vm => selectedSidebarVM === null || vm.uid === selectedSidebarVM)) rows.appendChild(createVMCard(vm, selectedSidebarVM !== null));
			renderInstanceTree();
			if (focusInstance) {
				for (const card of rows.children) {
					if (card.getAttribute('data-instance') === focusInstance) card.focus({preventScroll: true});
				}
			}
			if (focusVM && focusAction) {
				const container = focusAction === 'instance' ? document.getElementById('instance-tree') : rows;
				for (const button of container.querySelectorAll('[data-vm]')) {
					if (button.getAttribute('data-vm') === focusVM && button.getAttribute('data-action') === focusAction) button.focus({preventScroll: true});
				}
			}
			if ((focusAction === 'instance' && !present.has(focusVM)) || (focusInstance && !present.has(focusInstance))) {
				document.getElementById('instances-nav').focus({preventScroll: true});
			}
			updateVMStatisticsOptions();
			updateHistorySources();
			renderInstanceLayout();
		}

		function selectSidebarItem(item) {
			selectedSidebarVM = item.getAttribute('data-action') === 'instance' ? item.getAttribute('data-vm') : null;
			for (const link of document.querySelectorAll('.sidebar nav button, .sidebar nav summary')) {
				link.classList.toggle('active', link === item);
				if (link === item) link.setAttribute('aria-current', 'true');
				else link.removeAttribute('aria-current');
			}
		}

		function initWorkspace() {
			document.getElementById('all-instances').addEventListener('click', () => {
				showAllInstances();
				revealPanel('machines-panel');
			});
			for (const button of document.querySelectorAll('[data-reveal]')) {
				button.addEventListener('click', () => {
					if (selectedSidebarVM !== null) showAllInstances();
					revealPanel(button.getAttribute('data-reveal'));
					if (button.tagName === 'SUMMARY') button.focus({preventScroll: true});
					if (button.closest('.sidebar')) {
						selectSidebarItem(button);
					}
				});
			}
			document.getElementById('console-panel').addEventListener('toggle', function() {
				if (this.open && term && typeof term.fit === 'function') term.fit();
			});
			document.getElementById('statistics-vm').addEventListener('change', function() {
				renderVMStatistics();
				const source = document.getElementById('stats-history-source');
				const key = this.value ? 'vm:' + this.value : 'all';
				if (Array.from(source.options).some(option => option.value === key)) source.value = key;
				renderStatsHistory();
			});
			document.getElementById('statistics-panel').addEventListener('toggle', function() {
				if (this.open) {
					renderVMStatistics();
					renderStatsHistory();
				}
			});
		}

    async function refresh() {
      const body = await api('/api/v1/vms');
			statsHistory.record(body.daemon || {}, body.vms || [], Date.now());
      showCards(body.daemon || {});
      showRows(body.vms || []);
			const counts = ['running', 'idle', 'paused', 'stopped'].map(state => dashboardVMs.filter(vm => vm.state === state).length + ' ' + state);
			document.getElementById('fleet-summary').textContent = counts.join(' · ') + ' · ' + dashboardVMs.length + ' machines · Updated ' + new Date().toLocaleTimeString();
			if (document.getElementById('statistics-panel').open) renderVMStatistics();
			renderStatsHistory();
			await refreshGlobalConfigs();
			if (document.getElementById('switch-panel').open && !document.getElementById('switch-panel').hidden) await refreshSwitch().catch(switchError);
    }

		function ensureTerminal() {
			if (term) return;
			const InlineTerminalCtor = createInlineTerminalCtor();
			term = new InlineTerminalCtor();
			consoleHint.textContent = 'Running built-in terminal mode.';
			term.attachCustomKeyEventHandler(function(ev) {
				if (ev.type !== 'keydown') {
					return true;
				}
				const key = (ev.key || '').toLowerCase();
				const hasSelection = !!(term && typeof term.hasSelection === 'function' && term.hasSelection());

				if ((ev.ctrlKey || ev.metaKey) && !ev.shiftKey && key === 'l') {
					term.clear();
					ev.preventDefault();
					return false;
				}

				if ((ev.ctrlKey || ev.metaKey) && !ev.shiftKey && key === 'c') {
					if (hasSelection || !consoleSessionID) {
						return true;
					}
					queueConsoleInput('\x03');
					ev.preventDefault();
					return false;
				}

				if (!ev.ctrlKey && !ev.metaKey && key === 'delete') {
					if (consoleSessionID) {
						queueConsoleInput('\x1b[3~');
					}
					ev.preventDefault();
					return false;
				}

				if (((ev.ctrlKey && ev.shiftKey) || ev.metaKey) && key === 'v') {
					if (navigator.clipboard && navigator.clipboard.readText) {
						navigator.clipboard.readText().then(function(text) {
							if (text) {
								queueConsoleInput(text);
							}
						}).catch(function(err) {
							consoleStatus.textContent = String(err.message || err);
						});
					}
					ev.preventDefault();
					return false;
				}

				return true;
			});
			term.open(consoleTermEl);
			if (typeof term.fit === 'function') {
				term.fit();
			}
			term.writeln('kube-vm web console ready.');
			term.writeln('Use Open Console to attach.\\r\\n');
			consoleTermEl.addEventListener('paste', function(ev) {
				if (!consoleSessionID) {
					return;
				}
				const text = ev.clipboardData && ev.clipboardData.getData ? ev.clipboardData.getData('text') : '';
				if (text) {
					queueConsoleInput(text);
					ev.preventDefault();
				}
			});
			term.onData(function(data) {
				queueConsoleInput(data);
			});
			window.addEventListener('resize', function() {
				if (term && typeof term.fit === 'function') {
					term.fit();
				}
			});
		}

		function createInlineTerminalCtor() {
			function InlineTerminal() {
				this.el = null;
				this.handlers = [];
				this.keyHandlers = [];
				this.ansi = { bold: false, fg: '', bg: '' };
			}

			InlineTerminal.prototype.loadAddon = function(addon) {
				if (addon && typeof addon.fit === 'function') {
					addon.fit();
				}
			};

			InlineTerminal.prototype.fit = function() {
			};

			InlineTerminal.prototype.attachCustomKeyEventHandler = function(fn) {
				this.keyHandlers.push(fn);
			};

			InlineTerminal.prototype.open = function(el) {
				this.el = el;
				this.el.className = 'console-fallback';
				this.el.tabIndex = 0;
				const self = this;

				this.el.addEventListener('keydown', function(ev) {
					for (let i = 0; i < self.keyHandlers.length; i++) {
						if (!self.keyHandlers[i](ev)) {
							return;
						}
					}

					let out = '';
					if (ev.key === 'Enter') {
						out = '\r';
					} else if (ev.key === 'Backspace') {
						out = '\x7f';
					} else if (ev.key === 'Delete') {
						out = '\x1b[3~';
					} else if (ev.key === 'Tab') {
						out = '\t';
					} else if (ev.key === 'ArrowUp') {
						out = '\x1b[A';
					} else if (ev.key === 'ArrowDown') {
						out = '\x1b[B';
					} else if (ev.key === 'ArrowRight') {
						out = '\x1b[C';
					} else if (ev.key === 'ArrowLeft') {
						out = '\x1b[D';
					} else if (ev.ctrlKey && ev.key && ev.key.length === 1) {
						const c = ev.key.toUpperCase().charCodeAt(0);
						if (c >= 65 && c <= 90) {
							out = String.fromCharCode(c - 64);
						}
					} else if (!ev.metaKey && !ev.altKey && ev.key && ev.key.length === 1) {
						out = ev.key;
					}

					if (out !== '') {
						ev.preventDefault();
						for (let i = 0; i < self.handlers.length; i++) {
							self.handlers[i](out);
						}
					}
				});

				this.el.addEventListener('paste', function(ev) {
					const text = ev.clipboardData && ev.clipboardData.getData ? ev.clipboardData.getData('text') : '';
					if (text) {
						ev.preventDefault();
						for (let i = 0; i < self.handlers.length; i++) {
							self.handlers[i](text);
						}
					}
				});
			};

			InlineTerminal.prototype.writeln = function(s) {
				this.write(String(s) + '\n');
			};

			InlineTerminal.prototype._stateToStyle = function() {
				let style = '';
				if (this.ansi.fg) {
					style += 'color:' + this.ansi.fg + ';';
				}
				if (this.ansi.bg) {
					style += 'background-color:' + this.ansi.bg + ';';
				}
				if (this.ansi.bold) {
					style += 'font-weight:700;';
				}
				return style;
			};

			InlineTerminal.prototype._applySGR = function(params) {
				const fg = ['#101410', '#cc6666', '#8dc891', '#e8d48a', '#7fa7d6', '#bf8ed8', '#7fd0cf', '#d8d8d8'];
				const fgBright = ['#6f7780', '#ff8f8f', '#b7f1b9', '#ffe7a8', '#9ec3ff', '#ddb2ff', '#a8f5f5', '#ffffff'];
				const bg = ['#101410', '#5b1f1f', '#1f5b2e', '#5b4d1f', '#1f355b', '#4a1f5b', '#1f5b58', '#c8c8c8'];
				const bgBright = ['#374047', '#7f3232', '#327f45', '#7f6d32', '#324f7f', '#69327f', '#327f7a', '#ffffff'];

				if (!params.length) {
					params = [0];
				}

				for (let i = 0; i < params.length; i++) {
					const code = params[i];
					if (code === 0) {
						this.ansi.bold = false;
						this.ansi.fg = '';
						this.ansi.bg = '';
						continue;
					}
					if (code === 1) {
						this.ansi.bold = true;
						continue;
					}
					if (code === 22) {
						this.ansi.bold = false;
						continue;
					}
					if (code === 39) {
						this.ansi.fg = '';
						continue;
					}
					if (code === 49) {
						this.ansi.bg = '';
						continue;
					}
					if (code >= 30 && code <= 37) {
						this.ansi.fg = fg[code - 30];
						continue;
					}
					if (code >= 90 && code <= 97) {
						this.ansi.fg = fgBright[code - 90];
						continue;
					}
					if (code >= 40 && code <= 47) {
						this.ansi.bg = bg[code - 40];
						continue;
					}
					if (code >= 100 && code <= 107) {
						this.ansi.bg = bgBright[code - 100];
						continue;
					}
				}
			};

			InlineTerminal.prototype.write = function(s) {
				if (!this.el) {
					return;
				}
				s = String(s);
				let i = 0;
				let chunk = '';
				const self = this;

				function flushChunk() {
					if (!chunk) {
						return;
					}
					const span = document.createElement('span');
					const style = self._stateToStyle();
					if (style) {
						span.style.cssText = style;
					}
					span.textContent = chunk;
					self.el.appendChild(span);
					chunk = '';
				}

				while (i < s.length) {
					const ch = s[i];
					if (ch === '\x1b' && s[i+1] === '[') {
						flushChunk();
						let j = i + 2;
						while (j < s.length && !(/[A-Za-z]/).test(s[j])) {
							j++;
						}
						if (j < s.length) {
							const cmd = s[j];
							if (cmd === 'm') {
								const raw = s.slice(i+2, j).trim();
								const params = raw === '' ? [0] : raw.split(';').map(function(v) {
									const n = parseInt(v, 10);
									return isNaN(n) ? 0 : n;
								});
								this._applySGR(params);
							}
							i = j + 1;
							continue;
						}
					}

					if (ch === '\r') {
						i++;
						continue;
					}

					if (ch === '\n') {
						flushChunk();
						this.el.appendChild(document.createElement('br'));
						i++;
						continue;
					}

					chunk += ch;
					i++;
				}

				flushChunk();
				this.el.scrollTop = this.el.scrollHeight;
			};

			InlineTerminal.prototype.onData = function(fn) {
				this.handlers.push(fn);
			};

			InlineTerminal.prototype.focus = function() {
				if (this.el) {
					this.el.focus();
				}
			};

			InlineTerminal.prototype.clear = function() {
				if (this.el) {
					this.el.textContent = '';
				}
			};

			InlineTerminal.prototype.reset = function() {
				this.clear();
			};

			return InlineTerminal;
		}

		function enableFallbackConsole(message) {
			if (fallbackMode) {
				return;
			}
			fallbackMode = true;
			fallbackControls.style.display = 'block';
			consoleHint.textContent = message + ' Output remains readable, and input can be sent via the fallback textarea.';
			consoleTermEl.className = 'console-fallback';
			consoleTermEl.textContent = 'kube-vm web console fallback ready.\nUse Open Console to attach.\n\n';
		}

		function appendConsole(text) {
			ensureTerminal();
			if (term) {
				term.write(text);
				return;
			}
			consoleTermEl.textContent += text;
			consoleTermEl.scrollTop = consoleTermEl.scrollHeight;
		}

		function queueConsoleInput(data) {
			if (!consoleSessionID) {
				return;
			}
			if (consoleReadOnly) {
				return;
			}
			inputBuffer += data;
			if (inputFlushTimer) {
				return;
			}
			inputFlushTimer = setTimeout(function() {
				inputFlushTimer = null;
				flushConsoleInput().catch(function(err) {
					consoleStatus.textContent = String(err.message || err);
				});
			}, 20);
		}

		async function flushConsoleInput() {
			if (!consoleSessionID || inputBuffer === '') {
				return;
			}
			if (consoleReadOnly) {
				inputBuffer = '';
				return;
			}
			const data = inputBuffer;
			inputBuffer = '';
			await api('/api/v1/console/input?id=' + encodeURIComponent(consoleSessionID), {
				method: 'POST',
				headers: { 'Content-Type': 'text/plain' },
				body: data
			});
    }

		async function pollConsole(sessionID) {
			if (!sessionID || sessionID !== consoleSessionID) return;
      try {
				const body = await api('/api/v1/console/poll?id=' + encodeURIComponent(sessionID) + '&offset=' + encodeURIComponent(String(consoleOffset || 0)));
				if (sessionID !== consoleSessionID) {
					return;
				}
        if (typeof body.offset === 'number' && Number.isFinite(body.offset) && body.offset >= 0) {
					consoleOffset = body.offset;
				}
        if (body.data_b64) {
					const decoded = decodeConsoleChunk(body.data_b64);
          appendConsole(decoded);
        }
        if (body.closed) {
          consoleStatus.textContent = 'console closed by backend';
					consoleSessionID = '';
					consoleSessionUID = '';
				resetConsoleSessionState();
				setConsoleMode(false, false);
          return;
        }
      } catch (err) {
				if (sessionID !== consoleSessionID) {
					return;
				}
        consoleStatus.textContent = String(err.message || err);
      }
			if (sessionID === consoleSessionID) {
				consolePollTimer = setTimeout(function() {
					pollConsole(sessionID);
				}, 250);
      }
    }

		function buildConsoleShareUrl(mode) {
			if (!consoleSessionID) {
				throw new Error('open console first');
			}
			const url = new URL(window.location.origin + '/console');
			url.searchParams.set('console_session', consoleSessionID);
			url.searchParams.set('console_mode', mode === 'ro' ? 'ro' : 'rw');
			const uid = consoleSessionUID || consoleUID.value.trim();
			if (uid) {
				url.searchParams.set('console_uid', uid);
			}
			return url.toString();
		}

		function openConsoleWindow() {
			if (!consoleSessionID) {
				throw new Error('open console first');
			}
			const mode = consoleShareModeEl && consoleShareModeEl.value === 'ro' ? 'ro' : 'rw';
			const shareUrl = buildConsoleShareUrl(mode);
			copyTextToClipboard(shareUrl).catch(function() {});
			const popup = window.open(shareUrl, '_blank', 'width=980,height=680,resizable=yes,scrollbars=yes');
			if (!popup) {
				throw new Error('popup blocked by the browser');
			}
			if (consoleStatus) {
				consoleStatus.textContent = 'shared console URL copied and opened (' + mode + ')';
			}
			return popup;
		}

		async function copyConsoleShareLink() {
			if (!consoleSessionID) {
				throw new Error('open console first');
			}
			const mode = consoleShareModeEl && consoleShareModeEl.value === 'ro' ? 'ro' : 'rw';
			const shareUrl = buildConsoleShareUrl(mode);
			await copyTextToClipboard(shareUrl);
			if (consoleStatus) {
				consoleStatus.textContent = 'shared console URL copied (' + mode + ')';
			}
		}

		async function copyTextToClipboard(text) {
			if (navigator.clipboard && navigator.clipboard.writeText) {
				await navigator.clipboard.writeText(text);
				return true;
			}
			const ta = document.createElement('textarea');
			ta.value = text;
			ta.setAttribute('readonly', 'readonly');
			ta.style.position = 'fixed';
			ta.style.left = '-9999px';
			ta.style.top = '0';
			document.body.appendChild(ta);
			ta.focus();
			ta.select();
			let copied = false;
			try {
				copied = document.execCommand && document.execCommand('copy');
			} catch (_) {
				copied = false;
			}
			ta.remove();
			if (copied) {
				return true;
			}
			window.prompt('Copy this shared console URL', text);
			return false;
		}

		function revealConsole() {
			const panel = consoleTermEl && consoleTermEl.closest ? consoleTermEl.closest('.panel') : consoleTermEl;
			if (panel && panel.tagName === 'DETAILS') panel.open = true;
			if (term && typeof term.fit === 'function') term.fit();
			if (panel && panel.scrollIntoView) {
				panel.scrollIntoView({ behavior: 'smooth', block: 'start' });
			}
		}

		function delay(ms) {
			return new Promise(function(resolve) {
				setTimeout(resolve, ms);
			});
		}

		function setConsoleMode(isReadOnly, isShared) {
			consoleReadOnly = !!isReadOnly;
			consoleShared = !!isShared;
			if (fallbackControls) {
				fallbackControls.style.display = consoleReadOnly ? 'none' : '';
			}
			if (consoleShareModeEl && consoleShared) {
				consoleShareModeEl.value = consoleReadOnly ? 'ro' : 'rw';
			}
		}

		function resetConsoleSessionState() {
			consoleOffset = 0;
			inputBuffer = '';
			resetConsoleDecoder();
			if (inputFlushTimer) {
				clearTimeout(inputFlushTimer);
				inputFlushTimer = null;
			}
			if (consolePollTimer) {
				clearTimeout(consolePollTimer);
				consolePollTimer = null;
			}
		}

    async function openConsole() {
      const uid = consoleUID.value.trim();
      if (!uid) throw new Error('console uid is required');
			if (selectedSidebarVM !== null && uid !== selectedSidebarVM) throw new Error('Console target does not match the selected instance.');
			ensureTerminal();
			const closing = closeConsole();
			const generation = consoleOpenGeneration;
			await closing;
			if (generation !== consoleOpenGeneration) return;
      const body = await api('/api/v1/console/open?uid=' + encodeURIComponent(uid), { method: 'POST' });
			if (generation !== consoleOpenGeneration || (selectedSidebarVM !== null && selectedSidebarVM !== uid)) {
				await api('/api/v1/console/close?id=' + encodeURIComponent(body.session_id), {method: 'POST'});
				return;
			}
      consoleSessionID = body.session_id;
			consoleSessionUID = uid;
			resetConsoleSessionState();
			setConsoleMode(false, false);
			if (term) {
				term.reset();
				term.writeln('connected to ' + uid + '\\r\\n');
			} else {
				consoleTermEl.textContent += 'connected to ' + uid + '\n\n';
			}
      consoleStatus.textContent = 'console opened for ' + uid;
			revealConsole();
			if (term) {
				term.focus();
			}
			pollConsole(consoleSessionID);
    }

		async function attachSharedConsole(sessionID, uid, mode) {
			if (!sessionID) {
				throw new Error('console session is required');
			}
			ensureTerminal();
			const closing = closeConsole();
			const generation = consoleOpenGeneration;
			await closing;
			if (generation !== consoleOpenGeneration) return;
			if (selectedSidebarVM !== null && selectedSidebarVM !== uid) throw new Error('Console target does not match the selected instance.');
			consoleSessionID = sessionID;
			consoleSessionUID = uid || '';
			resetConsoleSessionState();
			setConsoleMode(mode === 'ro', true);
			if (term) {
				term.reset();
				term.writeln('shared console connected' + (uid ? ' to ' + uid : '') + '\r\n');
				if (consoleReadOnly) {
					term.writeln('read-only view\r\n');
				}
			} else {
				consoleTermEl.textContent += 'shared console connected' + (uid ? ' to ' + uid : '') + '\n';
				if (consoleReadOnly) {
					consoleTermEl.textContent += 'read-only view\n';
				}
			}
			consoleStatus.textContent = 'shared console opened' + (consoleReadOnly ? ' (read-only)' : ' (read-write)');
			revealConsole();
			if (term) {
				term.focus();
			}
			pollConsole(consoleSessionID);
		}

		async function openConsoleWithRetry(uid, attempts, delayMs) {
			let lastErr = null;
			const tries = Math.max(1, attempts || 1);
			for (let i = 0; i < tries; i++) {
				if (selectedSidebarVM !== null && uid !== selectedSidebarVM) throw new Error('Console target does not match the selected instance.');
				consoleUID.value = uid;
				try {
					if (i > 0) {
						consoleStatus.textContent = 'retrying console connect for ' + uid + ' (' + (i + 1) + '/' + tries + ')';
					}
					await openConsole();
					return;
				} catch (err) {
					lastErr = err;
					if (i === tries - 1) {
						break;
					}
					await delay(delayMs || 150);
				}
			}
			throw lastErr || new Error('console connect failed');
		}

		async function sendFallbackInput() {
			if (!consoleSessionID) throw new Error('open console first');
			if (consoleReadOnly) throw new Error('shared console is read-only');
			const text = fallbackInput.value;
			if (!text) {
				return;
			}
			await api('/api/v1/console/input?id=' + encodeURIComponent(consoleSessionID), {
				method: 'POST',
				headers: { 'Content-Type': 'text/plain' },
				body: text
			});
			fallbackInput.value = '';
		}

    async function closeConsole() {
			const generation = ++consoleOpenGeneration;
      if (!consoleSessionID) return;
      const sid = consoleSessionID;
			const wasShared = consoleShared;
      consoleSessionID = '';
			consoleSessionUID = '';
			resetConsoleSessionState();
			setConsoleMode(false, false);
			if (!wasShared) {
				await api('/api/v1/console/close?id=' + encodeURIComponent(sid), { method: 'POST' });
				if (generation !== consoleOpenGeneration) return;
				consoleStatus.textContent = 'console closed';
			} else {
				consoleStatus.textContent = 'shared console closed locally';
			}
			if (term) {
				term.writeln('\\r\\n[console closed]');
			} else {
				consoleTermEl.textContent += '\n[console closed]\n';
			}
    }

		let startPending = false;
    startFormEl.addEventListener('submit', async (ev) => {
      ev.preventDefault();
			if (startPending) return;
			startPending = true;
			const provisionFields = document.getElementById('provision-fields');
			provisionFields.disabled = true;
			const sshAccessFields = document.getElementById('ssh-access-fields');
			sshAccessFields.disabled = true;
      statusEl.textContent = 'starting vm...';
      try {
        const fd = new FormData(ev.target);
			const runConfig = collectFormConfig();
			const plaintextInput = document.getElementById('start-no-encryption');
			const noEncryption = plaintextInput?.checked === true;
			if (noEncryption) {
				if (!String(runConfig.snapshot || '').trim()) throw new Error('Plaintext checkpoint input requires a checkpoint path.');
				if (!window.confirm('Launch from a plaintext checkpoint? The checkpoint state is unencrypted and may contain secrets. Encrypted input will be rejected. Future memory writes remain encrypted by default.')) {
					statusEl.textContent = 'start canceled';
					return;
				}
			}
			if (runConfig.nics.some(nic => nic.nat)) {
				const fixedCmdline = ensureDHCPInCmdline(fd.get('cmdline'), true);
				fd.set('cmdline', fixedCmdline);
				runConfig.cmdline = fixedCmdline;
				if (cmdlineInputEl) {
					cmdlineInputEl.value = fixedCmdline;
				}
			}
        const payload = {};
        for (const pair of fd.entries()) {
          if (typeof pair[1] === 'string' && pair[1].trim() !== '') payload[pair[0]] = pair[1];
        }
				delete payload.no_encryption;
				if (noEncryption) payload.no_encryption = true;
        payload.nics = runConfig.nics.map(({auto_tap, ...nic}) => nic);
        if (runConfig.nics.length) {
          payload.tap = runConfig.tap;
          payload.nat = runConfig.nat;
          payload.vhost = runConfig.vhost;
        }
				if (runConfig.vsock && !payload.vsock) payload.vsock = runConfig.vsock;
				payload.io_uring_block = runConfig.io_uring_block;
				payload.auto_cow = runConfig.auto_cow;
				payload.memory_balancing = runConfig.memory_balancing;
				payload.nested_virtualization = runConfig.nested_virtualization;
				if (runConfig.memory_min !== undefined) payload.memory_min = runConfig.memory_min;
				payload.io_uring_queue_depth = runConfig.io_uring_queue_depth;
				payload.activity_timeout = runConfig.activity_timeout;
				payload.activity_disk_timeout = runConfig.activity_disk_timeout;
				payload.wake_on_network = runConfig.wake_on_network;
				if (runConfig.ssh_access) payload.ssh_access = runConfig.ssh_access;
				const provision = await collectProvisionEntries(runConfig);
				if (provision.length) payload.provision = provision;
        const body = await api('/api/v1/vms/start', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) });
				if (plaintextInput) plaintextInput.checked = false;
				clearProvisionRows();
				clearSSHAccess();
			statusEl.textContent = 'started ' + body.uid;
			if (startConnectEl && startConnectEl.checked && body.uid) {
				try {
					consoleStatus.textContent = 'opening console for ' + body.uid + '...';
					await openConsoleWithRetry(body.uid, 10, 150);
				} catch (err) {
					consoleStatus.textContent = String(err.message || err);
				}
			}
			try {
				await refresh();
			} catch (err) {
				if (configStatusEl) configStatusEl.textContent = 'refresh failed: ' + String(err.message || err);
			}
			if (skipRememberRecentOnce) {
				skipRememberRecentOnce = false;
			} else {
				try {
					await rememberRecentConfig(runConfig, body.uid);
				} catch (err) {
					if (configStatusEl) {
						configStatusEl.textContent = String(err.message || err);
					}
				}
			}
      } catch (err) {
        const msg = err && err.message ? err.message : String(err);
        statusEl.textContent = 'start failed: ' + msg;
        if (configStatusEl) {
          configStatusEl.textContent = 'start failed: ' + msg;
        }
        if (consoleStatus) {
          consoleStatus.textContent = 'start failed: ' + msg;
        }
      } finally {
				startPending = false;
				provisionFields.disabled = false;
				sshAccessFields.disabled = false;
      }
    });

const refreshBtn = document.getElementById('refresh');
		document.getElementById('provision-add-file').addEventListener('click', () => addProvisionRow(false));
		document.getElementById('provision-add-directory').addEventListener('click', () => addProvisionRow(true));
		document.getElementById('provision-clear').addEventListener('click', clearProvisionRows);
		const consoleOpenBtn = document.getElementById('console-open');
		const consoleOpenWindowBtn = document.getElementById('console-open-window');
		const consoleCopyLinkBtn = document.getElementById('console-copy-link');
		const consoleCloseBtn = document.getElementById('console-close');
		const consoleFallbackSendBtn = document.getElementById('console-fallback-send');
		if (refreshBtn) refreshBtn.addEventListener('click', () => refresh().catch(err => statusEl.textContent = err.message));
		if (consoleOpenBtn) consoleOpenBtn.addEventListener('click', () => openConsole().catch(err => consoleStatus.textContent = err.message));
		if (consoleOpenWindowBtn) consoleOpenWindowBtn.addEventListener('click', () => openConsoleWindow().catch(err => consoleStatus.textContent = err.message));
		if (consoleCopyLinkBtn) consoleCopyLinkBtn.addEventListener('click', () => copyConsoleShareLink().catch(err => consoleStatus.textContent = err.message));
		if (consoleCloseBtn) consoleCloseBtn.addEventListener('click', () => closeConsole().catch(err => consoleStatus.textContent = err.message));
		if (consoleFallbackSendBtn) consoleFallbackSendBtn.addEventListener('click', () => sendFallbackInput().catch(err => consoleStatus.textContent = err.message));
		if (configSaveEl) {
			configSaveEl.addEventListener('click', saveCurrentConfig);
		}
		if (configClearRecentEl) {
			configClearRecentEl.addEventListener('click', async () => {
				try {
					await refreshGlobalConfigs();
					for (const item of loadSavedConfigs().filter(item => item.source === 'recent')) {
						await deleteConfigFromServer(item.id);
					}
					await refreshGlobalConfigs();
					if (configStatusEl) configStatusEl.textContent = 'cleared recent configuration history';
				} catch (err) {
					if (configStatusEl) configStatusEl.textContent = 'clear failed: ' + String(err.message || err);
				}
			});
		}
		if (configPanelEl) {
			configPanelEl.addEventListener('toggle', () => localStorage.setItem(savedConfigVisibilityKey, configPanelEl.open ? '1' : '0'));
			setSavedConfigsVisible(localStorage.getItem(savedConfigVisibilityKey) === '1');
		}

		let configRefreshPending = null;
		async function refreshGlobalConfigs() {
			if (configRefreshPending) return configRefreshPending;
			configRefreshPending = (async function() {
				let migrationError = null;
				try {
					for (const item of loadRecentConfigs()) {
						// No refresh from inside migration: uploads are serialized and retried on the next refresh.
						await saveConfigToServer(item.payload || {}, item.name, item.id, 'recent', item, true);
						const uploaded = JSON.stringify(item);
						localStorage.setItem(recentConfigKey, JSON.stringify(loadRecentConfigs().filter(x => JSON.stringify(x) !== uploaded)));
					}
				} catch (err) {
					migrationError = err;
				}
				window.__kubevmGlobalConfigs = await loadGlobalConfigRows();
				renderConfigRows();
				if (migrationError) throw migrationError;
			})();
			try {
				await configRefreshPending;
			} finally {
				configRefreshPending = null;
			}
		}

		initTheme();
		initStatsHistory();
		initWorkspace();
		initSwitch();
		ensureTerminal();
		initBaseDiskOptions();
		refreshGlobalConfigs().catch(err => {
			if (configStatusEl) configStatusEl.textContent = 'configuration refresh failed: ' + String(err.message || err);
		});
		renderConfigRows();
    refresh().catch(err => statusEl.textContent = err.message);
		const urlParams = new URLSearchParams(window.location.search);
		const autoConsoleSessionID = urlParams.get('console_session');
		const autoConsoleMode = (urlParams.get('console_mode') || '').toLowerCase();
		const autoConsoleUID = urlParams.get('console_uid') || urlParams.get('console');
		if (autoConsoleUID) {
			consoleUID.value = autoConsoleUID;
		}
		if (autoConsoleSessionID) {
			attachSharedConsole(autoConsoleSessionID, autoConsoleUID, autoConsoleMode).catch(err => consoleStatus.textContent = err.message);
		} else if (autoConsoleUID) {
			openConsole().catch(err => consoleStatus.textContent = err.message);
		}
` + automationScript + `
    setInterval(() => refresh().catch(() => {}), 5000);
  </script>
</body>
</html>`

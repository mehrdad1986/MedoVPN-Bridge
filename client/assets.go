// MedoFront Bridge - the control panel page.
//
// This is a fresh interface, not a reskin of the MedoVPN dashboard: a sectioned
// sidebar app with an onboarding wizard that asks for a certificate before the
// first start (and can generate one in place).
package main

const dashboardHTML = `<!doctype html>
<html lang="en" data-theme="dark">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="dark light">
<meta name="referrer" content="no-referrer">
<link rel="icon" href="data:image/svg+xml,%3Csvg%20xmlns='http://www.w3.org/2000/svg'%20viewBox='0%200%2024%2024'%3E%3Cpath%20fill='%23f4b740'%20d='M12%202l8%204v6c0%205-3.5%209.5-8%2010-4.5-.5-8-5-8-10V6z'/%3E%3C/svg%3E">
<title>MedoFront Bridge</title>
<style>
:root[data-theme=dark]{
  color-scheme:dark;
  --bg:#0d0f14;--bg2:#101319;--panel:#151922;--panel2:#1a1f2a;--line:#252b38;
  --text:#eef2f8;--muted:#9aa5ba;--soft:#7d89a3;
  --accent:#f4b740;--accent-ink:#20180a;--teal:#3ad6c0;--violet:#9d8cff;
  --ok:#3ad6a0;--warn:#f4b740;--bad:#ff6b7f;
  --glow:0 20px 60px #0006;
}
:root[data-theme=light]{
  color-scheme:light;
  --bg:#f5f2ec;--bg2:#efeae1;--panel:#fffdf9;--panel2:#f8f4ec;--line:#e2dbcf;
  --text:#1c1f26;--muted:#5f6472;--soft:#6d7280;
  --accent:#b67612;--accent-ink:#fffdf8;--teal:#0f8f7d;--violet:#5c48c9;
  --ok:#12876a;--warn:#a86f10;--bad:#c22f47;
  --glow:0 18px 44px #1c1f2614;
}
*{box-sizing:border-box}
html,body{height:100%}
body{margin:0;background:var(--bg);color:var(--text);
  font:14.5px/1.55 ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;
  -webkit-font-smoothing:antialiased}
body:before{content:"";position:fixed;inset:0;pointer-events:none;z-index:0;
  background:radial-gradient(600px 320px at 8% -6%,color-mix(in srgb,var(--accent) 12%,transparent),transparent 70%),
             radial-gradient(720px 380px at 100% 0%,color-mix(in srgb,var(--teal) 10%,transparent),transparent 72%)}
.shell{position:relative;z-index:1;display:grid;grid-template-columns:248px minmax(0,1fr);min-height:100vh}
aside{background:linear-gradient(180deg,var(--bg2),var(--bg));border-right:1px solid var(--line);padding:20px 16px;display:flex;flex-direction:column;gap:22px;position:sticky;top:0;height:100vh}
.brand{display:flex;align-items:center;gap:11px}
.mark{width:38px;height:38px;border-radius:11px;flex:0 0 auto;display:grid;place-items:center;
  background:linear-gradient(150deg,color-mix(in srgb,var(--accent) 92%,#fff 8%),color-mix(in srgb,var(--accent) 55%,#000 45%));
  box-shadow:0 6px 20px color-mix(in srgb,var(--accent) 32%,transparent)}
.mark svg{width:22px;height:22px}
.brand b{display:block;font-size:15.5px;letter-spacing:.01em}
.brand span{display:block;font-size:11px;color:var(--muted);letter-spacing:.06em;text-transform:uppercase}
nav{display:flex;flex-direction:column;gap:4px}
nav button{appearance:none;border:0;background:transparent;color:var(--muted);text-align:left;
  padding:10px 12px;border-radius:10px;font:inherit;font-weight:600;cursor:pointer;display:flex;align-items:center;gap:10px}
nav button:hover{background:var(--panel);color:var(--text)}
nav button.active{background:var(--panel);color:var(--text);box-shadow:inset 0 0 0 1px var(--line)}
nav button i{width:7px;height:7px;border-radius:50%;background:var(--soft);flex:0 0 auto}
nav button.active i{background:var(--accent);box-shadow:0 0 0 4px color-mix(in srgb,var(--accent) 18%,transparent)}
.side-foot{margin-top:auto;display:grid;gap:10px;font-size:11.5px;color:var(--muted)}
.side-foot .pill{display:flex;align-items:center;gap:8px;background:var(--panel);border:1px solid var(--line);border-radius:10px;padding:9px 11px}
.dot{width:9px;height:9px;border-radius:50%;background:var(--soft);flex:0 0 auto}
.dot.ok{background:var(--ok);box-shadow:0 0 0 3px color-mix(in srgb,var(--ok) 20%,transparent)}
.dot.warn{background:var(--warn);box-shadow:0 0 0 3px color-mix(in srgb,var(--warn) 20%,transparent)}
.dot.bad{background:var(--bad);box-shadow:0 0 0 3px color-mix(in srgb,var(--bad) 20%,transparent)}
main{padding:26px 30px 60px;max-width:1180px}
.topbar{display:flex;align-items:flex-start;justify-content:space-between;gap:18px;margin-bottom:22px;flex-wrap:wrap}
.topbar h1{font-size:21px;margin:0 0 4px;letter-spacing:-.01em}
.topbar p{margin:0;color:var(--muted);font-size:12.5px}
.top-actions{display:flex;gap:9px;align-items:center;flex-wrap:wrap}
.btn{appearance:none;border:1px solid transparent;border-radius:10px;padding:10px 15px;font:inherit;font-weight:650;
  cursor:pointer;background:var(--accent);color:var(--accent-ink);min-height:40px;transition:filter .15s,transform .05s}
.btn:hover{filter:brightness(1.06)}
.btn:active{transform:translateY(1px)}
.btn:disabled{opacity:.5;cursor:not-allowed}
.btn.ghost{background:var(--panel);color:var(--text);border-color:var(--line)}
.btn.teal{background:var(--teal);color:#04211d}
.btn.danger{background:transparent;border-color:color-mix(in srgb,var(--bad) 50%,transparent);color:var(--bad)}
.btn.sm{padding:7px 11px;min-height:34px;font-size:12.5px;border-radius:9px}
.btn.wide{width:100%;justify-content:center}
section.view{display:none;animation:fade .18s ease}
section.view.show{display:block}
@keyframes fade{from{opacity:0;transform:translateY(4px)}to{opacity:1;transform:none}}
.card{background:var(--panel);border:1px solid var(--line);border-radius:16px;padding:20px;box-shadow:var(--glow);margin-bottom:16px}
.card h2{font-size:15px;margin:0 0 3px;letter-spacing:.01em}
.card h2+.sub{margin:0 0 16px}
.sub{color:var(--muted);font-size:12.5px}
.row{display:grid;gap:14px}
.row.two{grid-template-columns:repeat(2,minmax(0,1fr))}
.row.three{grid-template-columns:repeat(3,minmax(0,1fr))}
@media(max-width:980px){.row.two,.row.three{grid-template-columns:1fr}}
.field{display:flex;flex-direction:column;gap:6px;min-width:0}
.field>label{font-size:11.5px;letter-spacing:.05em;text-transform:uppercase;color:var(--muted);font-weight:700}
.field input,.field select{width:100%;height:41px;background:var(--bg);border:1px solid var(--line);border-radius:10px;
  padding:0 12px;color:var(--text);font:inherit;outline:none}
.field input:focus,.field select:focus{border-color:var(--accent);box-shadow:0 0 0 3px color-mix(in srgb,var(--accent) 18%,transparent)}
.field .hint{font-size:11.5px;color:var(--soft)}
.inline{display:flex;gap:9px;align-items:center;flex-wrap:wrap}
.inline .field{flex:1 1 220px}
.check{display:flex;gap:10px;align-items:flex-start;background:var(--bg);border:1px solid var(--line);border-radius:11px;padding:12px 13px}
.check input{margin-top:2px;accent-color:var(--teal);width:16px;height:16px}
.check div{min-width:0}
.check b{display:block;font-size:13px}
.check span{font-size:11.5px;color:var(--muted)}
.mono{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace}
.route{display:grid;grid-template-columns:repeat(9,minmax(0,1fr));align-items:center;gap:6px;margin:6px 0 18px}
@media(max-width:860px){.route{grid-template-columns:1fr;gap:8px}.route .hop-arrow{transform:rotate(90deg);justify-self:center}}
.hop{background:var(--bg);border:1px solid var(--line);border-radius:12px;padding:11px 10px;text-align:center;min-width:0}
.hop b{display:block;font-size:12px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.hop span{display:block;font-size:10.5px;color:var(--soft);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.hop.ok{border-color:color-mix(in srgb,var(--ok) 55%,var(--line));background:color-mix(in srgb,var(--ok) 10%,var(--bg))}
.hop.active{border-color:color-mix(in srgb,var(--accent) 60%,var(--line));background:color-mix(in srgb,var(--accent) 12%,var(--bg))}
.hop.bad{border-color:color-mix(in srgb,var(--bad) 55%,var(--line));background:color-mix(in srgb,var(--bad) 10%,var(--bg))}
.hop-arrow{color:var(--soft);text-align:center;font-size:15px}
.stats{display:grid;grid-template-columns:repeat(4,minmax(0,1fr));gap:10px}
@media(max-width:980px){.stats{grid-template-columns:repeat(2,minmax(0,1fr))}}
.stat{background:var(--bg);border:1px solid var(--line);border-radius:12px;padding:12px 13px}
.stat span{display:block;font-size:10.5px;letter-spacing:.06em;text-transform:uppercase;color:var(--soft);font-weight:700}
.stat b{display:block;font-size:17px;margin-top:3px;font-variant-numeric:tabular-nums}
.stat i{font-style:normal;font-size:11.5px;color:var(--muted);font-weight:500}
.list{display:grid;gap:9px}
.line{display:flex;justify-content:space-between;gap:12px;align-items:center;background:var(--bg);border:1px solid var(--line);
  border-radius:11px;padding:11px 13px;font-size:12.5px}
.line b{font-size:12.5px}
.line .v{color:var(--muted);text-align:right;overflow-wrap:anywhere}
.chip{display:inline-flex;align-items:center;gap:7px;border:1px solid var(--line);border-radius:999px;padding:4px 10px;
  font-size:11px;font-weight:750;letter-spacing:.05em;text-transform:uppercase;color:var(--muted);background:var(--bg)}
.chip.ok{color:var(--ok);border-color:color-mix(in srgb,var(--ok) 45%,var(--line));background:color-mix(in srgb,var(--ok) 10%,var(--bg))}
.chip.warn{color:var(--warn);border-color:color-mix(in srgb,var(--warn) 45%,var(--line));background:color-mix(in srgb,var(--warn) 10%,var(--bg))}
.chip.bad{color:var(--bad);border-color:color-mix(in srgb,var(--bad) 45%,var(--line));background:color-mix(in srgb,var(--bad) 10%,var(--bg))}
.note{font-size:12.5px;color:var(--muted);margin-top:12px;min-height:19px;overflow-wrap:anywhere}
.note.ok{color:var(--ok)}
.note.bad{color:var(--bad)}
table{width:100%;border-collapse:collapse;font-size:12.5px}
th,td{text-align:left;padding:9px 10px;border-bottom:1px solid var(--line);vertical-align:top}
th{font-size:10.5px;letter-spacing:.06em;text-transform:uppercase;color:var(--soft)}
tbody tr:last-child td{border-bottom:0}
td.mono{font-size:11.5px;color:var(--muted);overflow-wrap:anywhere}
.logs{height:260px;overflow:auto;background:#05070b;border:1px solid var(--line);border-radius:12px;padding:13px;
  font:12px/1.6 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;color:#a9b7cd;white-space:pre-wrap}
:root[data-theme=light] .logs{background:#14181f;color:#c8d3e4}
.gauge{display:grid;grid-template-columns:1fr 1fr;gap:12px}
@media(max-width:700px){.gauge{grid-template-columns:1fr}}
.gauge .g{background:var(--bg);border:1px solid var(--line);border-radius:12px;padding:13px}
.gauge .g span{font-size:11px;letter-spacing:.06em;text-transform:uppercase;color:var(--soft);font-weight:700}
.gauge .bar{height:7px;border-radius:99px;background:var(--panel2);margin-top:9px;overflow:hidden}
.gauge .bar i{display:block;height:100%;width:0;border-radius:99px;background:linear-gradient(90deg,var(--teal),var(--accent));transition:width .5s ease}
.gauge .g b{display:block;margin-top:7px;font-size:14px;font-variant-numeric:tabular-nums}
details{border:1px solid var(--line);border-radius:12px;background:var(--bg);padding:0 14px}
details summary{cursor:pointer;padding:12px 0;font-weight:650;font-size:12.5px}
details[open]{padding-bottom:12px}
details p{margin:0 0 10px;color:var(--muted);font-size:12.5px}
.wizard{position:fixed;inset:0;z-index:50;display:none;place-items:center;padding:22px;
  background:color-mix(in srgb,var(--bg) 82%,transparent);backdrop-filter:blur(7px)}
.wizard.show{display:grid}
.wiz{width:min(760px,100%);max-height:92vh;overflow:auto;background:var(--panel);border:1px solid var(--line);
  border-radius:20px;box-shadow:0 40px 90px #0008;padding:26px}
.wiz h2{margin:0 0 6px;font-size:19px}
.wiz .steps{display:flex;gap:8px;margin:16px 0 20px;flex-wrap:wrap}
.wiz .steps span{font-size:11px;letter-spacing:.05em;text-transform:uppercase;font-weight:750;color:var(--soft);
  border:1px solid var(--line);border-radius:999px;padding:5px 11px}
.wiz .steps span.on{color:var(--accent);border-color:color-mix(in srgb,var(--accent) 55%,var(--line));
  background:color-mix(in srgb,var(--accent) 12%,transparent)}
.opt{display:grid;gap:10px;margin-bottom:16px}
.opt .o{display:flex;gap:12px;align-items:flex-start;border:1px solid var(--line);border-radius:13px;padding:14px;background:var(--bg)}
.opt .o.on{border-color:var(--accent);box-shadow:0 0 0 2px color-mix(in srgb,var(--accent) 20%,transparent)}
.opt .o .ic{width:32px;height:32px;border-radius:9px;background:var(--panel2);display:grid;place-items:center;flex:0 0 auto;color:var(--accent)}
.opt .o b{display:block;font-size:13.5px}
.opt .o span{display:block;font-size:12px;color:var(--muted)}
.files{display:grid;grid-template-columns:1fr 1fr;gap:11px;margin-bottom:14px}
@media(max-width:640px){.files{grid-template-columns:1fr}}
.files label{display:block;font-size:11px;text-transform:uppercase;letter-spacing:.05em;color:var(--muted);font-weight:700;margin-bottom:6px}
.files input[type=file]{width:100%;font-size:11.5px;color:var(--muted);background:var(--bg);border:1px dashed var(--line);
  border-radius:10px;padding:11px}
.wiz-foot{display:flex;gap:9px;justify-content:flex-end;flex-wrap:wrap;margin-top:8px}
.wiz .banner{background:color-mix(in srgb,var(--teal) 12%,var(--bg));border:1px solid color-mix(in srgb,var(--teal) 40%,var(--line));
  border-radius:12px;padding:13px 15px;font-size:12.5px;color:var(--text);margin-bottom:14px}
.sr{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0,0,0,0)}
:root{color-scheme:dark light}
::selection{background:color-mix(in srgb,var(--accent) 32%,transparent);color:var(--text)}
:focus{outline:none}
:focus-visible,button:focus-visible,a:focus-visible,input:focus-visible,select:focus-visible,summary:focus-visible,[tabindex]:focus-visible{outline:2px solid var(--accent);outline-offset:2px;border-radius:6px}
/* radar dish */
.radar-wrap{display:flex;gap:18px;align-items:flex-start;flex-wrap:wrap;margin-top:2px}
.radar-dish{position:relative;width:148px;height:148px;border-radius:50%;flex:0 0 auto;overflow:hidden;
  border:1px solid color-mix(in srgb,var(--ok) 40%,var(--line));
  background:radial-gradient(circle at 50% 50%, color-mix(in srgb,var(--ok) 13%,var(--bg)) 0%, var(--bg) 80%)}
.radar-dish::before,.radar-dish::after{content:"";position:absolute;border-radius:50%;border:1px solid color-mix(in srgb,var(--ok) 28%,transparent)}
.radar-dish::before{inset:23px}
.radar-dish::after{inset:46px}
.radar-cross{position:absolute;background:color-mix(in srgb,var(--ok) 20%,transparent)}
.radar-cross.h{left:0;right:0;top:50%;height:1px}
.radar-cross.v{top:0;bottom:0;left:50%;width:1px}
.radar-sweep{position:absolute;inset:0;border-radius:50%;opacity:.26;
  background:conic-gradient(from 0deg, color-mix(in srgb,var(--ok) 52%,transparent) 0deg, transparent 72deg, transparent 360deg);
  animation:radarspin 3.1s linear infinite}
.radar-dish.sweeping .radar-sweep{opacity:1}
@keyframes radarspin{to{transform:rotate(360deg)}}
.radar-core{position:absolute;left:50%;top:50%;width:8px;height:8px;margin:-4px 0 0 -4px;border-radius:50%;
  background:var(--ok);box-shadow:0 0 9px color-mix(in srgb,var(--ok) 70%,transparent)}
@media (prefers-reduced-motion:reduce){.radar-sweep{animation:none;opacity:.32}}
.radar-panel{flex:1 1 300px;min-width:270px}
.radar-hits{margin-top:12px}
.radar-hit{display:flex;align-items:center;gap:10px;border:1px solid color-mix(in srgb,var(--ok) 30%,var(--line));
  border-radius:10px;padding:8px 10px;margin-bottom:8px;background:color-mix(in srgb,var(--ok) 6%,var(--panel))}
.radar-hit .ip{font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:13px;color:var(--text)}
.radar-hit .ms{color:var(--muted);font-size:12px;margin-left:auto;white-space:nowrap}
.radar-hit .rank{color:var(--ok);font-size:11px;min-width:20px}
.radar-empty{color:var(--muted);font-size:13px;padding:8px 2px}
.radar-progress{height:6px;border-radius:999px;background:var(--line);overflow:hidden;margin-top:10px}
.radar-bar{height:100%;width:0%;background:var(--ok);border-radius:999px;transition:width .35s}
@media (prefers-reduced-motion:reduce){*,*::before,*::after{animation-duration:.01ms !important;animation-iteration-count:1 !important;transition-duration:.01ms !important}}
.btn.busy{pointer-events:none;opacity:.85}
.btn.busy::after{content:"";display:inline-block;width:13px;height:13px;margin-left:9px;vertical-align:-2px;border:2px solid currentColor;border-right-color:transparent;border-radius:50%;animation:spin .8s linear infinite}
@keyframes spin{to{transform:rotate(360deg)}}
.logs{scrollbar-width:thin;scrollbar-color:var(--panel2) transparent}
.logs::-webkit-scrollbar{width:10px;height:10px}
.logs::-webkit-scrollbar-thumb{background:var(--panel2);border-radius:99px}
.logs::-webkit-scrollbar-track{background:transparent}
@media(max-width:860px){
  .shell{grid-template-columns:1fr}
  aside{position:static;height:auto;flex-direction:row;align-items:center;flex-wrap:wrap;gap:10px;padding:12px 16px;border-right:0;border-bottom:1px solid var(--line)}
  .mark{width:30px;height:30px;border-radius:8px}.mark svg{width:17px;height:17px}
  .brand span{display:none}
  nav{flex-direction:row;flex-wrap:wrap;order:3;gap:6px;flex:1 1 100%}
  nav button{padding:8px 10px;font-size:12px;border:1px solid var(--line)}
  .side-foot{margin:0 0 0 auto;display:flex;align-items:center;gap:8px}
  .side-foot .pill{padding:6px 9px;font-size:11px}
  #sideVersion{display:none}
  .btn.wide{width:auto}
  main{padding:16px 14px 48px;max-width:none}
  .topbar h1{font-size:18px}
}
.hop.ok{animation:breathe 3.4s ease-in-out infinite}
@keyframes breathe{0%,100%{box-shadow:0 0 0 0 color-mix(in srgb,var(--ok) 0%,transparent)}50%{box-shadow:0 0 22px 2px color-mix(in srgb,var(--ok) 34%,transparent)}}
section.view.show .card{animation:riseIn .34s ease backwards}
section.view.show .card:nth-child(2){animation-delay:.06s}
section.view.show .card:nth-child(3){animation-delay:.12s}
section.view.show .card:nth-child(4){animation-delay:.18s}
@keyframes riseIn{from{opacity:0;transform:translateY(10px)}to{opacity:1;transform:none}}
.chip{transition:color .2s,border-color .2s,background .2s}
tbody tr{transition:background .15s}
tbody tr:hover{background:color-mix(in srgb,var(--panel2) 55%,transparent)}
kbd{display:inline-block;min-width:1.5em;text-align:center;background:var(--panel2);border:1px solid var(--line);border-bottom-width:2px;border-radius:5px;padding:0 4px;font:11px ui-monospace,SFMono-Regular,Menlo,monospace;color:var(--muted)}
#sideHint{font-size:11px;color:var(--soft)}
</style>
</head>
<body>
<div class="shell">
  <aside>
    <div class="brand">
      <div class="mark" aria-hidden="true">
        <svg viewBox="0 0 24 24" fill="none" stroke="#20180a" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round">
          <path d="M4 18V6l8 7 8-7v12"/>
        </svg>
      </div>
      <div><b>MedoFront</b><span>Bridge</span></div>
    </div>
    <nav id="nav" aria-label="Sections">
      <button data-view="overview" class="active"><i></i>Overview</button>
      <button data-view="fronting"><i></i>Domain fronting</button>
      <button data-view="blackout"><i></i>Blackout &amp; Radar</button>
      <button data-view="relay"><i></i>Relay connection</button>
      <button data-view="diagnostics"><i></i>Test &amp; debug</button>
      <details style="margin:8px 0"><summary style="cursor:pointer;padding:10px">Advanced</summary>
        <button data-view="dns"><i></i>Mini DNS server</button>
        <button data-view="api"><i></i>API &amp; budgets</button>
      </details>
      <button data-view="certificate"><i></i>Certificate</button>
      <button data-view="logs"><i></i>Logs</button>
    </nav>
    <div class="side-foot">
      <div class="pill"><span class="dot" id="sideDot"></span><span id="sideState">Stopped</span></div>
      <div id="sideVersion">MedoFront Bridge</div>
      <div id="sideHint">Press <kbd>1</kbd>–<kbd>7</kbd> to switch views</div>
      <button class="btn ghost sm wide" id="themeBtn" type="button" aria-label="Toggle color theme" aria-pressed="false">Light theme</button>
    </div>
  </aside>

  <main>
    <div class="topbar">
      <div>
        <h1 id="viewTitle">Overview</h1>
        <p id="viewSub">Domain fronting built in - one window, one process.</p>
      </div>
      <div class="top-actions">
        <span class="chip" id="stateChip">Stopped</span>
        <button class="btn teal" id="startBtn" type="button">Start relay VPN</button>
        <button class="btn ghost" id="stopBtn" type="button" disabled>Stop</button>
        <button class="btn danger" id="quitBtn" type="button">Quit</button>
      </div>
    </div>

    <!-- OVERVIEW -->
    <section class="view show" id="view-overview">
      <div class="card">
        <h2>Live path</h2>
        <p class="sub">Your browser never leaves this machine as plain text; MedoFront terminates TLS locally and re-sends the request through a CDN anchor.</p>
        <div class="route">
          <div class="hop" id="hopBrowser"><b>Browser</b><span id="hopBrowserSub">proxy</span></div>
          <div class="hop-arrow" aria-hidden="true">&#8594;</div>
          <div class="hop" id="hopLocal"><b>MedoFront</b><span>TLS MITM</span></div>
          <div class="hop-arrow" aria-hidden="true">&#8594;</div>
          <div class="hop" id="hopAnchor"><b>Front anchor</b><span id="hopAnchorSub">auto</span></div>
          <div class="hop-arrow" aria-hidden="true">&#8594;</div>
          <div class="hop" id="hopGas"><b>Apps Script</b><span id="hopGasSub">relay</span></div>
          <div class="hop-arrow" aria-hidden="true">&#8594;</div>
          <div class="hop" id="hopWorker"><b>Worker</b><span id="hopWorkerSub">egress</span></div>
        </div>
        <div class="stats">
          <div class="stat"><span>Requests</span><b id="stSent">0</b><i id="stSentSize">0 B sent</i></div>
          <div class="stat"><span>Responses</span><b id="stRecv">0</b><i id="stRecvSize">0 B received</i></div>
          <div class="stat"><span>Via fronting</span><b id="stFronted">0</b><i id="stBlocked">0 blocked</i></div>
          <div class="stat"><span>TLS handshakes</span><b id="stHandshakes">0</b><i id="stDns">0 DoH lookups</i></div>
        </div>
      </div>

      <div class="row two">
        <div class="card">
          <h2>Health</h2>
          <p class="sub">Fronting and the Apps Script relay are measured separately, so a failure points at the right layer.</p>
          <div class="list">
            <div class="line"><b><span class="dot" id="dotFront"></span> Fronting</b><span class="v" id="vFront">Not tested</span></div>
            <div class="line"><b><span class="dot" id="dotRelay"></span> Apps Script relay</b><span class="v" id="vRelay">Not tested</span></div>
            <div class="line"><b>Quality</b><span class="v"><span class="chip" id="chipQuality">--</span></span></div>
            <div class="line"><b>First byte</b><span class="v" id="vLatency">--</span></div>
            <div class="line"><b>Jitter</b><span class="v" id="vJitter">--</span></div>
            <div class="line"><b>Success rate</b><span class="v" id="vSuccess">--</span></div>
            <div class="line"><b><span class="dot" id="dotDoH"></span> DNS route</b><span class="v" id="vDoh">Loading resolver status...</span></div>
          </div>
          <div class="note" aria-live="polite" role="status" id="healthNote"></div>
          <div class="note" aria-live="polite" role="status" id="remoteResponseNote"></div>
        </div>

        <div class="card">
          <h2>Throughput</h2>
          <p class="sub">Sampled every few seconds while traffic flows.</p>
          <div class="gauge">
            <div class="g"><span>Upload</span><div class="bar"><i id="barUp"></i></div><b id="vUp">0 B/s</b></div>
            <div class="g"><span>Download</span><div class="bar"><i id="barDown"></i></div><b id="vDown">0 B/s</b></div>
          </div>
          <div class="inline" style="margin-top:14px">
            <button class="btn ghost sm" id="refreshIpBtn" type="button">Refresh exit IP</button>
            <a class="btn ghost sm" href="/api/ca/cert" download>Download certificate</a>
          </div>
          <div class="list" style="margin-top:14px">
            <div class="line"><b>Direct IP</b><span class="v mono" id="ipDirect">not measured</span></div>
            <div class="line"><b>Fronted IP</b><span class="v mono" id="ipFronted">not measured</span></div>
          </div>
          <div class="note" aria-live="polite" role="status" id="ipNote">Press &quot;Refresh exit IP&quot; to measure the exit addresses.</div>
        </div>
      </div>

      <div class="card">
        <h2>Getting your browser through MedoFront</h2>
        <p class="sub">Point an HTTP/HTTPS proxy at the address below; PAC or system-wide both work.</p>
        <div class="list">
          <div class="line"><b>Proxy address</b><span class="v mono"><span id="proxyAddr">127.0.0.1:5555</span><button class="btn ghost sm" id="copyProxyBtn" type="button" style="margin-left:10px">Copy</button></span></div>
          <div class="line"><b>Certificate</b><span class="v" id="certShort">not generated yet</span></div>
        </div>
        <details style="margin-top:12px">
          <summary>Firefox</summary>
          <p>Settings &#8594; Network Settings &#8594; Manual proxy configuration: HTTP Proxy 127.0.0.1, Port 5555, tick "Also use this proxy for HTTPS". Then import the MedoFront certificate under Privacy &amp; Security &#8594; Certificates &#8594; View Certificates &#8594; Authorities &#8594; Import, and tick "Trust this CA to identify websites".</p>
        </details>
        <details style="margin-top:8px">
          <summary>Chrome / Edge</summary>
          <p>These use the operating system proxy. Install the certificate into the OS/browser trust store from the Certificate tab, then set the system proxy to 127.0.0.1:5555.</p>
        </details>
      </div>
    </section>

    <!-- BLACKOUT MODE / RADAR -->
    <section class="view" id="view-blackout">
      <div class="card">
        <h2>Automatic network detection</h2>
        <p class="sub">MedoFront checks the last saved Google IP and DNS/DoH availability, then searches Google edges when needed. All supported websites travel through Apps Script and the Worker. Google is the network entry point, not a website restriction.</p>
        <input type="checkbox" id="blackoutMode" hidden>
        <div class="list"><div class="line"><b>Detected state</b><span class="v" id="networkState">Checking...</span></div><div class="line"><b>Detection</b><span class="v" id="networkMessage">Checking saved edge IPs...</span></div></div>
        <div class="list" style="margin-top:14px">
          <div class="line"><b>Last verified edge IP</b><span class="v mono" id="activeEdgeIP">not connected</span></div>
          <div class="line"><b>Radar-selected IPs</b><span class="v mono" id="edgeCandidates">216.239.38.120</span></div>
        </div>
        <div class="inline" style="margin-top:14px">
          <button class="btn" id="detectNetworkBtn" type="button">Detect the network condition</button>
          <button class="btn ghost" id="useBestIPsBtn" type="button" disabled>Use best 5 from Radar</button>
        </div>
        <div class="note" aria-live="polite" role="status" id="blackoutNote"></div>
      </div>

      <div class="card">
        <h2>Google edge Radar</h2>
        <p class="sub">Tests candidate Google IPv4 addresses directly on port 443, verifies the Google Search TLS certificate, ranks responsive edges, and can save the five fastest as automatic failover candidates. Scans may take time and are not proof that an edge will remain available.</p>
        <div class="radar-wrap">
          <div class="radar-dish" id="radarDish" aria-hidden="true">
            <div class="radar-cross h"></div><div class="radar-cross v"></div>
            <div class="radar-sweep"></div><div class="radar-core"></div>
          </div>
          <div class="radar-panel">
            <div class="field">
              <label for="radarRanges">Google IPv4 CIDR ranges</label>
              <textarea spellcheck="false" id="radarRanges" rows="2" autocomplete="off" placeholder="Empty scans the built-in Google edge ranges"></textarea>
            </div>
            <div class="field" style="margin-top:10px">
              <label for="radarSNI">Google Search SNI</label>
              <input spellcheck="false" id="radarSNI" autocomplete="off" value="www.google.com" readonly>
            </div>
            <div class="inline" style="margin-top:12px">
              <button class="btn" id="radarStartBtn" type="button">Start scan</button>
              <button class="btn ghost" id="radarStopBtn" type="button" disabled>Stop</button>
            </div>
            <div class="radar-progress" aria-hidden="true"><div class="radar-bar" id="radarBar"></div></div>
            <div class="hint" style="margin-top:6px"><span id="radarCount">Idle. Empty ranges use the built-in Google edge list.</span></div>
          </div>
        </div>
        <div class="radar-hits" id="radarHits"></div>
        <div class="note" aria-live="polite" role="status" id="radarNote"></div>
      </div>
    </section>

    <!-- FRONTING -->
    <section class="view" id="view-fronting">
      <div class="card">
        <h2>Separate Domain fronting mode</h2>
        <p class="sub">Starting Domain fronting stops the relay VPN. Only Domain fronting will handle browser traffic, without Apps Script or the Worker. It can work with compatible websites such as some video or social sites; support depends on the website and network.</p>
        <div class="banner" id="frontingModeStatus" role="status" aria-live="polite">Domain fronting is stopped.</div>
        <div class="inline" style="margin-top:14px"><button class="btn teal" id="standaloneBtn" type="button">Start</button><button class="btn ghost" id="standaloneStopBtn" type="button" disabled>Stop</button></div>
      </div>
      <div class="card">
        <h2>Anchor profile</h2>
        <p class="sub">The anchor is the domain whose TLS handshake your ISP sees. The real destination travels in the HTTP Host header, so the CDN routes to it while the network sees the anchor.</p>
        <div class="row two">
          <div class="field">
            <label for="frontID">Profile</label>
            <select id="frontID"></select>
            <div class="hint">Automatic picks the anchor per destination (Google for Google traffic, Fastly for GitHub, and so on).</div>
          </div>
          <div class="field">
            <label for="localDNS">Legacy local suffixes (read only)</label>
            <input spellcheck="false" id="localDNS" placeholder="ir, localhost, lan" autocomplete="off" readonly>
            <div class="hint">Kept for settings compatibility. These suffixes do not create direct bypass routes; relay browsing always uses Apps Script.</div>
          </div>
          <div class="field">
            <label for="frontSNI">Custom anchor SNI (optional)</label>
            <input spellcheck="false" id="frontSNI" placeholder="e.g. cdn.example.com" autocomplete="off">
            <div class="hint">Leave empty to use the built-in profiles.</div>
          </div>
          <div class="field">
            <label for="frontDialHost">Custom anchor address (optional)</label>
            <input spellcheck="false" id="frontDialHost" placeholder="host name or IP; defaults to the SNI" autocomplete="off">
          </div>
        </div>
        <div class="check" style="margin-top:14px">
          <input type="checkbox" id="blockAds">
          <div><b>Block known ad and tracker hosts</b><span>doubleclick, googlesyndication, google-analytics, googletagmanager. Blocked hosts get a local 403 instead of a relayed request.</span></div>
        </div>
        <div class="inline" style="margin-top:16px">
          <button class="btn" id="saveFrontBtn" type="button">Save fronting settings</button>
          <button class="btn ghost" id="testFrontBtn" type="button">Test fronting</button>
        </div>
        <div class="note" aria-live="polite" role="status" id="frontNote"></div>
      </div>

      <div class="card">
        <h2>Built-in anchors</h2>
        <p class="sub">These are the profiles compiled into the app. Certificate names listed for each one are what the edge may present.</p>
        <table>
          <thead><tr><th>Profile</th><th>SNI seen by the ISP</th><th>Dial target</th><th>Accepted certificate names</th></tr></thead>
          <tbody id="anchorRows"></tbody>
        </table>
      </div>

      <div class="card">
        <h2>How the connection is built</h2>
        <div class="list">
          <div class="line"><b>1. DNS</b><span class="v">Standalone fronting uses saved DNS answers or a literal IP anchor. Refresh missing answers through the relay before switching modes. Direct DNS and direct DoH fallback are disabled. The relay uses selected Google IPs.</span></div>
          <div class="line"><b>2. TCP</b><span class="v">Connection goes to the anchor's IP, with known ISP block-page ranges rejected.</span></div>
          <div class="line"><b>3. TLS</b><span class="v">Chrome-fingerprinted ClientHello (uTLS) with the anchor as SNI; the certificate is verified against the anchor names.</span></div>
          <div class="line"><b>4. HTTP</b><span class="v">Host header and request path carry the real destination; the CDN edge forwards it.</span></div>
        </div>
      </div>
    </section>

    <!-- DNS / DIAGNOSTICS -->
    <section class="view" id="view-dns">
      <div class="card">
        <h2>DNS resolver health</h2>
        <p class="sub">Relay mode resolves websites remotely and refreshes mini DNS through Apps Script → Worker → DoH. Domain fronting mode resolves new browsing and video-CDN names through TLS-fronted DoH without Apps Script or system DNS. Its mini DNS listener continues serving saved answers. During a forced blackout, only the selected Google relay IPs are used.</p>
        <div class="list">
          <div class="line"><b>Resolver status</b><span class="v"><span class="chip" id="dohChip">loading</span></span></div>
          <div class="line"><b>Mini-DNS route</b><span class="v" id="dnsRoute">Loading...</span></div>
          <div class="line"><b>Active DoH provider</b><span class="v" id="dnsProvider">Loading...</span></div>
          <div class="line"><b>Website DNS</b><span class="v" id="dnsDestination">Remote Worker fetch</span></div>
          <div class="line"><b>Last answer source</b><span class="v" id="dnsLastSource">No DNS lookup yet</span></div>
          <div class="line"><b>Cache hits</b><span class="v" id="dnsCacheHits">0</span></div>
          <div class="line"><b>Relayed DNS queries</b><span class="v" id="vDohQueries">0</span></div>
          <div class="line"><b>Failed relayed lookups</b><span class="v" id="vDohFailures">0</span></div>
          <div class="line"><b>Saved domains</b><span class="v" id="vDnsCache">0</span></div>
          <div class="line"><b>Legacy suffixes (no direct bypass)</b><span class="v mono" id="vLocalDns">ir, localhost, local, lan, internal</span></div>
        </div>
        <div class="inline" style="margin-top:14px">
          <button class="btn ghost sm" id="flushDnsBtn" type="button">Clear temporary anchor cache</button>
          <button class="btn ghost sm" id="goFrontingBtn" type="button">Open fronting tests</button>
          <button class="btn ghost sm" id="goRelayBtn" type="button">Open relay test</button>
        </div>
        <div class="note" aria-live="polite" role="status" id="dnsNote"></div>
        <div class="note" aria-live="polite" role="status" id="dnsActionNote"></div>
      </div>
      <div class="card">
        <h2>Persistent mini DNS server</h2><p class="sub">Validated IP answers are saved on disk. A curated manifest contains over 200 global domains. Refresh uses Apps Script - Worker - DoH, including during a blackout. Missing IPs are not fabricated. Browsing itself is resolved by the remote Worker and does not require every website to exist in this cache.</p>
<div class="list"><div class="line"><b>Saved / manifest domains</b><span class="v" id="dnsSaved">Loading...</span></div><div class="line"><b>UDP / TCP listener</b><span class="v" id="dnsListener">Loading...</span></div><div class="line"><b>Refresh</b><span class="v" id="dnsRefreshState">Idle</span></div></div>
<div class="note" id="dnsListenerNotice" role="status"></div>
<div class="inline"><button class="btn ghost" id="dnsRefreshBtn" type="button">Refresh through relay</button><button class="btn ghost" id="dnsWindowsBtn" type="button">Read Windows DNS cache</button><button class="btn ghost" id="dnsExportBtn" type="button">Export DNS JSON</button><button class="btn ghost" id="dnsImportBtn" type="button">Import DNS JSON</button></div>
<input type="file" id="dnsImportFile" accept=".json,application/json" hidden><div class="field"><label for="dnsListen">Mini DNS listener (restart required to change)</label><input id="dnsListen" type="text" value="127.0.0.1:5353" autocomplete="off"></div>
<p class="sub">Browsers do not expose private DNS caches to a local page. Export Chromium net-export JSON, then import its DNS records. Windows DNS settings are never changed.</p><button class="btn ghost" id="dnsBrowserBtn" type="button">Import browser net-export</button><input type="file" id="dnsBrowserFile" accept=".json,application/json" hidden><div class="note" id="dnsStoreNote" role="status"></div>
<details><summary>Saved records</summary><button class="btn ghost" id="dnsRecordsBtn" type="button">Load records</button><pre id="dnsRecords" style="max-height:320px;overflow:auto;white-space:pre-wrap"></pre></details>
</div><div class="card"><h2>DoH providers</h2><p class="sub">Mini-DNS queries and provider tests use the relay. This provider does not control the remote Worker's website resolver. Only pressing Detect the network condition runs separate direct DNS/DoH reachability probes; background monitoring and browsing do not use them.</p>
<div class="field"><label for="preferredDoH">Preferred provider</label><select id="preferredDoH"></select></div><div class="inline"><button class="btn" id="dnsProviderSaveBtn" type="button">Save DNS provider</button><button class="btn ghost" id="dnsProvidersBtn" type="button">Test all providers through relay</button></div><div class="note" id="dnsProviderNote" role="status"></div><pre id="dnsProviderResults" style="white-space:pre-wrap;max-height:320px;overflow:auto"></pre>
      </div>
    </section>

    <!-- RELAY -->
    <section class="view" id="view-relay">
      <div class="card">
        <h2>Browser listener</h2><div class="inline"><button class="btn ghost" id="listenerStartBtn" type="button">Connect browser listener</button><button class="btn ghost" id="listenerStopBtn" type="button">Disconnect browser listener</button></div>
        <p class="sub">Loopback only. Your browser's HTTP and HTTPS proxy both point here.</p>
        <div class="inline">
          <div class="field"><label for="browserIP">Bind IP</label><input spellcheck="false" id="browserIP" value="127.0.0.1" autocomplete="off"></div>
          <div class="field" style="flex:0 0 150px"><label for="browserPort">Port</label><input id="browserPort" type="number" min="1" max="65535" value="5555"></div>
        </div>
      </div>

      <div class="card">
        <h2>Windows system proxy</h2><label class="check"><input type="checkbox" id="autoSystemProxy"><span>Connect Windows proxy automatically when Start succeeds</span></label>
        <p class="sub">Optionally route Windows apps that honor the current-user HTTP proxy through MedoFront. The previous Windows proxy values are restored when you disconnect, stop, or exit MedoFront. This does not create a full-tunnel VPN or cover apps that ignore Windows proxy settings.</p>
        <div class="line"><b>Status</b><span class="v" id="systemProxyStatus">Not connected</span></div>
        <div class="inline" style="margin-top:14px">
          <button class="btn" id="systemProxyBtn" type="button" disabled>Connect Windows proxy</button>
        </div>
        <div class="note" aria-live="polite" role="status" id="systemProxyNote"></div>
      </div>

      <div class="card">
        <h2>Apps Script relay</h2><div class="field"><label for="relayHistory">Previously entered URLs (remembered automatically)</label><select id="relayHistory"><option value="">Choose a previous URL...</option></select></div>
        <p class="sub">The relay credentials come from your Code.gs deployment. They are stored locally with 0600 permissions.</p>
        <div class="row two">
          <div class="field"><label for="gasURL">Deployment URL</label><input spellcheck="false" id="gasURL" placeholder="https://script.google.com/macros/s/.../exec" autocomplete="off"></div>
          <div class="field"><label for="authKey">AUTH_KEY</label>
            <div class="inline"><input spellcheck="false" id="authKey" type="password" autocomplete="off" style="flex:1 1 auto">
            <button class="btn ghost sm" id="showKeyBtn" type="button">Show</button></div>
          </div>
        </div>
        <div class="row two" style="margin-top:14px">
          <div class="field"><label for="profileSelect">Saved profiles</label><select id="profileSelect"></select></div>
          <div class="field"><label for="profileName">Name for this profile</label><input spellcheck="false" id="profileName" placeholder="e.g. main worker" autocomplete="off"></div>
        </div>
        <div class="inline" style="margin-top:15px">
          <button class="btn ghost" id="saveProfileBtn" type="button">Save profile</button>
          <button class="btn ghost" id="deleteProfileBtn" type="button">Delete selected</button>
          <button class="btn" id="testRelayBtn" type="button">Test full relay</button>
        </div>
        <div class="note" aria-live="polite" role="status" id="relayNote"></div>
      </div>

      <div class="card">
        <h2>Optional Worker diagnostics</h2><p class="sub">This never bypasses Apps Script. The capability test checks the Worker behind the relay.</p><div class="field"><label for="workerURL">Worker URL (optional)</label><input id="workerURL" type="text" value="" autocomplete="off"></div><div class="field"><label for="workerKey">Worker key (optional)</label><input id="workerKey" type="password" value="" autocomplete="off"></div><button class="btn ghost" id="workerTestBtn" type="button">Test Worker capabilities</button></div><div class="card"><h2>Apply</h2>
        <p class="sub">Saving here writes the form to disk; Start applies it. Tests always use what is on screen right now.</p>
        <div class="inline">
          <button class="btn teal" id="saveRelayBtn" type="button">Save settings</button>
          <button class="btn ghost" id="reloadBtn" type="button">Reload saved values</button>
        </div>
        <div class="note" aria-live="polite" role="status" id="settingsNote"></div>
      </div>

      <div class="card">
        <h2>Backup &amp; restore</h2>
        <p class="sub">One JSON file with your settings and every saved profile — including the AUTH_KEY. Download it before reinstalling, or keep it safe so a dead machine does not mean a dead relay. The file is exactly as secret as a password; never share it. Restoring replaces current settings and profiles and applies on the next Start.</p>
        <div class="inline" style="margin-top:12px">
          <button class="btn ghost" id="backupDownloadBtn" type="button">Download backup</button>
          <button class="btn ghost" id="backupRestoreBtn" type="button">Restore from file&hellip;</button>
          <input type="file" id="backupFile" accept=".json,application/json" class="sr" aria-hidden="true">
        </div>
        <div class="note" aria-live="polite" role="status" id="backupNote"></div>
      </div>
    </section>

    <!-- CERTIFICATE -->
    <section class="view" id="view-diagnostics"><div class="card"><h2>Test every connection layer</h2><p class="sub">Checks configuration, VPN adapters, listener, certificate presence, Google TLS, Apps Script - Worker - internet, Worker capabilities, and mini DNS. A TLS handshake alone is not a relay pass.</p><div class="field"><label for="diagnosticTarget">Optional website to test through Apps Script</label><input id="diagnosticTarget" type="text" value="https://www.youtube.com/" autocomplete="off"></div><button class="btn ghost" id="diagnosticsBtn" type="button">Run diagnostics</button><div class="note" id="diagnosticNote" role="status"></div><div id="diagnosticResults"></div></div></section>
<section class="view" id="view-api"><div class="card"><h2>Usage and request budgets</h2><p class="sub">Persistent UTC-day local counters include Apps Script POST attempts, retries and tests. Set your own budget; remaining provider quota cannot be inferred from this client's counters. Worker analytics can report account usage with a token.</p><div class="field"><label for="gasDailyLimit">Apps Script daily budget (0 = unknown)</label><input id="gasDailyLimit" type="number" value="0" autocomplete="off"></div><div class="field"><label for="workerDailyLimit">Worker daily budget (0 = unknown)</label><input id="workerDailyLimit" type="number" value="0" autocomplete="off"></div><pre id="usageSummary" style="white-space:pre-wrap">Loading...</pre></div>
<div class="card"><h2>Cloudflare API</h2><p class="sub">Read operations use Apps Script. Tokens require Workers/Analytics read permissions. Tokens are included in settings backups; keep them private.</p><div class="field"><label for="cloudflareAccountID">Account ID</label><input id="cloudflareAccountID" type="text" value="" autocomplete="off"></div><div class="field"><label for="cloudflareWorkerName">Worker name</label><input id="cloudflareWorkerName" type="text" value="" autocomplete="off"></div><div class="field"><label for="cloudflareAPIToken">API token</label><input id="cloudflareAPIToken" type="password" value="" autocomplete="off"></div><div class="inline"><button class="btn ghost" data-provider="cloudflare" data-action="verify">Verify token</button><button class="btn ghost" data-provider="cloudflare" data-action="settings">Worker settings</button><button class="btn ghost" data-provider="cloudflare" data-action="deployments">Deployments</button><button class="btn ghost" data-provider="cloudflare" data-action="analytics">Today's usage and errors</button><button class="btn ghost" data-provider="cloudflare" data-action="logs">Recent Worker logs</button></div></div><div class="card"><h2>Google Apps Script API</h2><p class="sub">Use an OAuth access token with Apps Script read scopes. An API key cannot read private execution history. Expired tokens need renewal.</p><div class="field"><label for="googleScriptID">Apps Script project ID</label><input id="googleScriptID" type="text" value="" autocomplete="off"></div><div class="field"><label for="googleAccessToken">OAuth access token</label><input id="googleAccessToken" type="password" value="" autocomplete="off"></div><div class="inline"><button class="btn ghost" data-provider="google" data-action="processes">Recent executions</button><button class="btn ghost" data-provider="google" data-action="deployments">Deployments</button></div></div><div class="card"><button class="btn ghost" id="saveAPIBtn" type="button">Save API settings and budgets</button><div class="note" id="apiNote" role="status"></div><pre id="providerOutput" style="white-space:pre-wrap;max-height:480px;overflow:auto"></pre></div></section>
<section class="view" id="view-certificate">
      <div class="card">
        <h2>Certificate in use</h2>
        <p class="sub">Domain fronting needs HTTPS interception on this machine, so MedoFront presents sites with a leaf certificate signed by a local CA that your browser must trust.</p>
        <div class="list">
          <div class="line"><b>Status</b><span class="v"><span class="chip" id="certChip">missing</span></span></div>
          <div class="line"><b>Subject</b><span class="v" id="certSubject">--</span></div>
          <div class="line"><b>Expires</b><span class="v" id="certExpiry">--</span></div>
          <div class="line"><b>Fingerprint (SHA-256)</b><span class="v mono" id="certFp">--</span></div>
          <div class="line"><b>File</b><span class="v mono" id="certPath">--</span></div>
          <div class="line"><b>Browsers rejecting it</b><span class="v" id="certRejects">0</span></div>
        </div>
        <div class="inline" style="margin-top:16px">
          <button class="btn" id="installCertBtn" type="button">Install certificate</button>
          <a class="btn ghost" href="/api/ca/cert" download>Download .crt</a>
          <button class="btn ghost" id="regenCertBtn" type="button">Generate new</button>
        </div>
        <div class="note" aria-live="polite" role="status" id="certNote"></div>
        <details style="margin-top:14px">
          <summary>Why is a certificate required?</summary>
          <p>Domain fronting hides the destination inside the HTTP request. To see and re-wrap that request, MedoFront has to decrypt the browser's HTTPS session locally and then open its own fronted TLS session to the CDN. The local CA makes the first step transparent to your browser. It never leaves this machine; keep the .key file private.</p>
        </details>
      </div>

      <div class="card">
        <h2>Generate a certificate</h2>
        <p class="sub">Creates an ECDSA P-256 CA, valid for five years. Any previous generated pair is moved to a backup folder, not deleted.</p>
        <div class="inline">
          <div class="field"><label for="certCN">Common name</label><input spellcheck="false" id="certCN" placeholder="MedoFront Bridge Local Inspection CA"></div>
          <div style="flex:0 0 auto"><button class="btn teal" id="genCertBtn" type="button">Generate</button></div>
        </div>
        <div class="note" aria-live="polite" role="status" id="genNote"></div>
      </div>

      <div class="card">
        <h2>Use a certificate you already have</h2>
        <p class="sub">Upload a CA certificate and its matching private key (PEM). The pair is validated before it is accepted, and the proxy must be stopped.</p>
        <div class="files">
          <div><label for="upCert">Certificate (.crt, .pem, .cer)</label><input id="upCert" type="file" accept=".crt,.cer,.pem,.der"></div>
          <div><label for="upKey">Private key (.key, .pem)</label><input id="upKey" type="file" accept=".key,.pem,.der"></div>
        </div>
        <div class="inline">
          <button class="btn ghost" id="uploadPairBtn" type="button">Upload pair</button>
          <button class="btn danger" id="forgetPairBtn" type="button">Remove uploaded pair</button>
        </div>
        <div class="note" aria-live="polite" role="status" id="uploadNote"></div>
      </div>
    </section>

    <!-- LOGS -->
    <section class="view" id="view-logs">
      <div class="card">
        <h2>Log</h2>
        <p class="sub">Everything MedoFront writes, including per-request relay failures. Hosts are only listed when -v is set.</p>
        <div class="logs" id="logBox" role="log" aria-live="polite" aria-label="Application log"></div>
        <div class="inline" style="margin-top:12px">
          <button class="btn ghost sm" id="refreshLogsBtn" type="button">Refresh</button>
          <button class="btn ghost sm" id="copyLogsBtn" type="button">Copy</button>
          <button class="btn ghost sm" id="autoLogsBtn" type="button" aria-pressed="true">Auto: on</button>
        </div>
      </div>
    </section>
  </main>
</div>

<!-- Onboarding wizard -->
<div class="wizard" id="wizard" role="dialog" aria-modal="true" aria-labelledby="wizTitle">
  <div class="wiz">
    <h2 id="wizTitle">Welcome to MedoFront Bridge</h2>
    <p class="sub">Two things before the first start: a certificate your browser trusts, and your Apps Script relay details.</p>
    <div class="steps">
      <span id="stepCA" class="on">1 · Certificate</span>
      <span id="stepRelay">2 · Relay</span>
      <span id="stepGo">3 · Start</span>
    </div>

    <div id="wizCA">
      <div class="banner" id="wizBanner">No certificate is installed yet. MedoFront can create one for you.</div>
      <div class="opt">
        <div class="o on" id="optGen">
          <div class="ic">&#9737;</div>
          <div><b>Generate a certificate now</b><span>Recommended. An ECDSA P-256 CA valid for five years, created locally and stored with owner-only permissions.</span></div>
        </div>
        <div class="o" id="optUp">
          <div class="ic">&#8681;</div>
          <div><b>Use a certificate I already have</b><span>Pick an existing CA certificate and its matching private key.</span></div>
        </div>
      </div>
      <div class="files" id="wizFiles" style="display:none">
        <div><label for="wizCert">Certificate file</label><input id="wizCert" type="file" accept=".crt,.cer,.pem,.der"></div>
        <div><label for="wizKey">Private key file</label><input id="wizKey" type="file" accept=".key,.pem,.der"></div>
      </div>
      <div class="note" aria-live="polite" role="status" id="wizNote"></div>
      <div class="wiz-foot">
        <button class="btn ghost" id="wizSkip" type="button">Skip for now</button>
        <button class="btn" id="wizCADo" type="button">Generate certificate</button>
        <button class="btn teal" id="wizCANext" type="button" style="display:none">Continue</button>
      </div>
    </div>

    <div id="wizRelay" style="display:none">
      <div class="banner">Certificate ready. Now paste the Apps Script deployment URL and its AUTH_KEY, and pick an anchor.</div>
      <div class="field" style="margin-bottom:12px"><label for="wizGasURL">Apps Script deployment URL</label><input spellcheck="false" id="wizGasURL" placeholder="https://script.google.com/macros/s/.../exec" autocomplete="off"></div>
      <div class="field" style="margin-bottom:12px"><label for="wizAuthKey">AUTH_KEY</label><input spellcheck="false" id="wizAuthKey" type="password" autocomplete="off"></div>
      <div class="field" style="margin-bottom:12px"><label for="wizFrontID">Anchor profile</label><select id="wizFrontID"></select></div>
      <div class="note" aria-live="polite" role="status" id="wizRelayNote"></div>
      <div class="wiz-foot">
        <button class="btn ghost" id="wizRelayBack" type="button">Back</button>
        <button class="btn" id="wizRelaySave" type="button">Save and test</button>
        <button class="btn teal" id="wizRelayNext" type="button">Continue</button>
      </div>
    </div>

    <div id="wizGo" style="display:none">
      <div class="banner">All set. Start MedoFront, then point your browser proxy at the address below.</div>
      <div class="list">
        <div class="line"><b>Proxy address</b><span class="v mono" id="wizProxyAddr">127.0.0.1:5555</span></div>
        <div class="line"><b>Certificate</b><span class="v" id="wizCertState">generated</span></div>
      </div>
      <div class="note" aria-live="polite" role="status" id="wizGoNote"></div>
      <div class="wiz-foot">
        <button class="btn ghost" id="wizInstall" type="button">Install certificate</button>
        <a class="btn ghost" href="/api/ca/cert" download>Download .crt</a>
        <button class="btn ghost" id="wizClose" type="button">Close</button>
        <button class="btn teal" id="wizStart" type="button">Start MedoFront</button>
      </div>
    </div>
  </div>
</div>

<script type="application/json" id="boot">__BOOT_DATA__</script>
<script>
"use strict";
var boot = JSON.parse(document.getElementById("boot").textContent);
var $ = function (id) { return document.getElementById(id); };
var BUILT_IN = "builtin-default";
var state = { running: false, cfgState: "", profiles: boot.profiles || [], fronts: boot.fronts || [], googleEdgeIPs: [], radarFound: [], activeEdgeIP: "", autoLogs: true, lastBytes: null, lastAt: 0, upRate: 0, downRate: 0, ipBusy: false, measured: {} };
$("sideVersion").textContent = "MedoFront Bridge" + (boot.version ? " · v" + boot.version : "");

/* ---------- helpers ---------- */
function fmtBytes(n) {
  n = Number(n) || 0;
  if (n < 1024) return n + " B";
  if (n < 1048576) return (n / 1024).toFixed(1) + " KiB";
  if (n < 1073741824) return (n / 1048576).toFixed(1) + " MiB";
  return (n / 1073741824).toFixed(2) + " GiB";
}
function fmtRate(n) { return fmtBytes(n) + "/s"; }
function ms(n) { n = Number(n) || 0; return n <= 0 ? "--" : Math.round(n) + " ms"; }
function esc(v) { return String(v == null ? "" : v).replace(/[&<>"']/g, function (c) { return ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]; }); }
function setText(id, value) { var el = $(id); if (el && el.textContent !== String(value)) el.textContent = value; }
function setDot(id, kind) { var el = $(id); if (el) el.className = "dot" + (kind ? " " + kind : ""); }
function setChip(id, text, kind) { var el = $(id); if (!el) return; el.className = "chip" + (kind ? " " + kind : ""); el.textContent = text; }
function note(id, message, kind) { var el = $(id); if (!el) return; el.textContent = message || ""; el.className = "note" + (kind ? " " + kind : ""); }

function api(path, body) {
  var opts = { method: body === undefined ? "GET" : "POST", headers: {} };
  if (body !== undefined) { opts.headers["Content-Type"] = "application/json"; opts.body = JSON.stringify(body); }
  return fetch(path, opts).then(function (response) {
    return response.json().catch(function () { return { ok: false, message: "HTTP " + response.status }; })
      .then(function (data) {
        if (!response.ok || data.ok === false) throw new Error(data.message || ("HTTP " + response.status));
        return data;
      });
  });
}
function post(path, body) { return api(path, body || {}); }
function uiLog(message) { post("/api/ui-log", { message: message }).catch(function () { }); }

/* ---------- form <-> settings ---------- */
function formSettings() {
  return Object.assign({}, state.settings || {}, {
    browserIP: $("browserIP").value.trim(),
    browserPort: Number($("browserPort").value) || 5555,
    gasURL: $("gasURL").value.trim(),
    authKey: $("authKey").value,
    frontID: $("frontID").value,
    frontSNI: $("frontSNI").value.trim(),
    frontDialHost: $("frontDialHost").value.trim(),
    localDNSSuffixes: $("localDNS").value.trim(),
    blockAds: $("blockAds").checked,
    blackoutMode: $("blackoutMode").checked,
    googleEdgeIPs: state.googleEdgeIPs.slice(0, 5),
    networkMode: (state.settings || {}).networkMode || "auto", standalone: false,
    autoSystemProxy: $("autoSystemProxy").checked,
    workerURL: $("workerURL").value.trim(), workerKey: $("workerKey").value,
    preferredDoH: $("preferredDoH").value || (state.settings || {}).preferredDoH || "https://cloudflare-dns.com/dns-query",
    dnsListen: $("dnsListen").value.trim(),
    gasDailyLimit: Math.max(0, Number($("gasDailyLimit").value) || 0), workerDailyLimit: Math.max(0, Number($("workerDailyLimit").value) || 0),
    cloudflareAccountID: $("cloudflareAccountID").value.trim(), cloudflareWorkerName: $("cloudflareWorkerName").value.trim(), cloudflareAPIToken: $("cloudflareAPIToken").value,
    googleScriptID: $("googleScriptID").value.trim(), googleAccessToken: $("googleAccessToken").value
  });
}
function fillForm(s) {
  if (!s) return;
  state.settings = Object.assign({}, s);
  ["workerURL", "workerKey", "dnsListen", "cloudflareAccountID", "cloudflareWorkerName", "cloudflareAPIToken", "googleScriptID", "googleAccessToken"].forEach(function(id) { $(id).value = s[id] || (id === "dnsListen" ? "127.0.0.1:5353" : ""); });
  $("autoSystemProxy").checked = s.autoSystemProxy !== false;
  $("gasDailyLimit").value = s.gasDailyLimit || 0; $("workerDailyLimit").value = s.workerDailyLimit || 0;
  if ($("preferredDoH").options.length) $("preferredDoH").value = s.preferredDoH || "https://cloudflare-dns.com/dns-query";
  if (s.browserIP) $("browserIP").value = s.browserIP;
  if (s.browserPort) $("browserPort").value = s.browserPort;
  $("gasURL").value = s.gasURL || "";
  $("authKey").value = s.authKey || "";
  $("frontID").value = s.frontID || "auto";
  $("frontSNI").value = s.frontSNI || "";
  $("frontDialHost").value = s.frontDialHost || "";
  $("localDNS").value = s.localDNSSuffixes || "";
  $("blockAds").checked = s.blockAds !== false;
  $("blackoutMode").checked = !!s.blackoutMode;
  state.googleEdgeIPs = Array.isArray(s.googleEdgeIPs) ? s.googleEdgeIPs.slice(0, 5) : [];
  setText("edgeCandidates", state.googleEdgeIPs.join(", ") || "216.239.38.120 (default)");
  $("wizGasURL").value = s.gasURL || "";
  $("wizAuthKey").value = s.authKey || "";
}

/* ---------- views ---------- */
var TITLES = {
  overview: ["Overview", "Domain fronting built in - one window, one process."],
  blackout: ["Blackout & Radar", "Automatic network detection and Google edge failover for all relayed websites."],
  fronting: ["Domain fronting", "Choose the anchor for the separate HTTPS fronting mode."],
  dns: ["DNS & diagnostics", "Resolver health, cache state, and targeted connection tests."],
  relay: ["Relay & profiles", "Browser listener, Apps Script credentials and saved profiles."],
  certificate: ["Certificate", "The local CA your browser has to trust before HTTPS works."],
  diagnostics: ["Test & debug", "Check each connection layer and test websites through Apps Script."],
  api: ["API & budgets", "Provider status, execution history and persistent accounting."],
  logs: ["Logs", "Everything MedoFront writes to its log."]
};
function showView(name) {
  document.querySelectorAll("section.view").forEach(function (section) { section.classList.toggle("show", section.id === "view-" + name); });
  document.querySelectorAll("nav button").forEach(function (button) {
    var on = button.getAttribute("data-view") === name;
    button.classList.toggle("active", on);
    if (on) button.setAttribute("aria-current", "page"); else button.removeAttribute("aria-current");
  });
  var t = TITLES[name] || TITLES.overview;
  setText("viewTitle", t[0]); setText("viewSub", t[1]);
  if (name === "logs") refreshLogs();
}
document.querySelectorAll("nav button").forEach(function (button) {
  button.addEventListener("click", function () { showView(button.getAttribute("data-view")); });
});
var VIEW_KEYS = { "1": "overview", "2": "fronting", "3": "blackout", "4": "dns", "5": "relay", "6": "certificate", "7": "logs" };
document.addEventListener("keydown", function (e) {
  if (e.ctrlKey || e.metaKey || e.altKey) return;
  var tag = (e.target && e.target.tagName) || "";
  if (/^(INPUT|SELECT|TEXTAREA)$/.test(tag)) return;
  var view = VIEW_KEYS[e.key];
  if (view) { e.preventDefault(); showView(view); }
});

/* ---------- anchor/profile selects ---------- */
function renderFrontOptions() {
  var selects = [$("frontID"), $("wizFrontID")];
  selects.forEach(function (select) {
    if (!select) return;
    var current = (boot.settings && boot.settings.frontID) || "auto";
    select.innerHTML = "";
    var auto = document.createElement("option");
    auto.value = "auto"; auto.textContent = "Automatic (per destination)";
    select.appendChild(auto);
    (state.fronts || []).forEach(function (front) {
      var option = document.createElement("option");
      option.value = front.id; option.textContent = front.name;
      select.appendChild(option);
    });
    var custom = document.createElement("option");
    custom.value = "custom"; custom.textContent = "Custom anchor (fill in below)";
    select.appendChild(custom);
    select.value = current;
  });
  var rows = $("anchorRows");
  rows.innerHTML = "";
  (state.fronts || []).forEach(function (front) {
    var row = document.createElement("tr");
    row.innerHTML = "<td><b>" + esc(front.name) + "</b></td><td class=mono>" + esc(front.sni) + "</td><td class=mono>" +
      esc(front.dialHost || "resolved from the SNI") + "</td><td class=mono>" + esc((front.verifyAs || []).join(", ")) + "</td>";
    rows.appendChild(row);
  });
}

function renderProfileOptions(data) {
  state.profiles = data.profiles || [];
  var select = $("profileSelect");
  select.innerHTML = "";
  var base = document.createElement("option");
  base.value = BUILT_IN; base.textContent = "Current settings";
  select.appendChild(base);
  state.profiles.forEach(function (profile) {
    if (profile.id === BUILT_IN) return;
    var option = document.createElement("option");
    option.value = profile.id; option.textContent = profile.name + " — " + profile.gasURL.replace(/^https:\/\//, "").slice(0, 42);
    select.appendChild(option);
  });
  select.value = data.activeProfileID || BUILT_IN;
  if (select.selectedIndex < 0) select.value = BUILT_IN;
  state.activeProfileID = select.value;
}

/* ---------- status rendering ---------- */
function renderStatus(s) {
	state.status = s;
  var ca = s.ca || {};
  state.running = !!s.running;
  state.standalone = !!s.standalone;
  state.activeEdgeIP = s.activeEdgeIP || "";

  var chipKind = !s.running ? "" : (s.standalone ? s.frontWorking : s.frontWorking && s.gasConnected) ? "ok" : "warn";
  var stateLabel = s.state === "starting" ? "Starting" : s.state === "stopping" ? "Stopping" : s.running ? (s.standalone ? "Domain fronting" : s.gasConnected ? "Relay VPN connected" : "Relay VPN running") : "Stopped";
  setChip("stateChip", stateLabel, chipKind);
  setText("sideState", stateLabel);
  setDot("sideDot", s.running ? ((s.standalone ? s.frontWorking : s.gasConnected) ? "ok" : "warn") : "");

  var changing = !!state.lifecycleBusy || s.state === "starting" || s.state === "stopping";
  $("startBtn").disabled = changing || (s.running && !s.standalone);
  $("stopBtn").disabled = changing || !s.running;
  $("listenerStartBtn").disabled = $("startBtn").disabled;
  $("listenerStopBtn").disabled = $("stopBtn").disabled;
  $("standaloneBtn").disabled = changing || (s.running && s.standalone);
  $("standaloneStopBtn").disabled = changing || !s.running || !s.standalone;
  $("quitBtn").disabled = changing;
  setText("frontingModeStatus", s.running && s.standalone ? "Relay VPN is stopped. Only Domain fronting is running. Connect your browser to the local proxy; compatible websites can use this separate mode." : s.running ? "Domain fronting is stopped. The relay VPN is running. Press Start here to switch to Domain fronting only." : "Domain fronting and the relay VPN are stopped.");

  /* path hops */
  setText("hopBrowserSub", s.browserAddress || "proxy");
  $("hopBrowser").className = "hop" + (s.running ? " ok" : "");
  setText("hopBrowserSub", !s.running ? "proxy stopped" : s.browserConnected ? "traffic active" : "listening · idle");
  $("hopLocal").className = "hop" + (s.running ? " ok" : "");
  $("hopAnchor").className = "hop" + (!s.frontKnown ? "" : s.frontWorking ? " ok" : " bad");
  setText("hopAnchorSub", s.frontProfile || "auto");
  $("hopGas").className = "hop" + (s.standalone ? "" : !s.gasKnown ? "" : s.gasConnected ? " ok" : " bad");
  $("hopWorker").className = "hop" + (!s.standalone && s.gasConnected ? " ok" : "");
  setText("hopGasSub", s.standalone ? "stopped" : "relay");
  setText("hopWorkerSub", s.standalone ? "not used" : "egress");

  /* counters */
  setText("stSent", s.sentRequests || 0);
  setText("stSentSize", fmtBytes(s.sentBytes) + " sent");
  setText("stRecv", s.receivedResponses || 0);
  setText("stRecvSize", fmtBytes(s.receivedBytes) + " received");
  setText("stFronted", s.frontedRequests || 0);
  setText("stBlocked", (s.blockedRequests || 0) + " blocked");
  setText("stHandshakes", s.frontHandshakes || 0);
  setText("stDns", (s.frontDNSQueries || 0) + " DoH lookups");
  setText("certRejects", s.certRejects || 0);
  setText("activeEdgeIP", s.activeEdgeIP || "not connected yet");
  setText("edgeCandidates", (s.googleEdgeIPs || []).join(", ") || "216.239.38.120 (default)");
  document.title = (s.running ? (s.gasConnected ? "Connected - " : "Running - ") : "") + "MedoFront Bridge";

  /* health */
  setDot("dotFront", !s.frontKnown ? "" : s.frontWorking ? "ok" : "bad");
  setText("vFront", s.frontMessage || "Not tested");
  setDot("dotRelay", s.standalone || !s.gasKnown ? "" : s.gasConnected ? "ok" : "bad");
  setText("vRelay", s.gasMessage || "Not tested");
  var quality = String(s.connectionQuality || "DISCONNECTED");
  var qualityKind = quality === "GOOD" ? "ok" : quality === "BAD" ? "bad" : quality === "NORMAL" ? "warn" : "";
  var qualityText = { GOOD: "Good", NORMAL: "Normal", BAD: "Poor", IDLE: "Idle", DISCONNECTED: "Disconnected" }[quality] || quality;
  setChip("chipQuality", qualityText, qualityKind);
  setText("vLatency", s.latencyReady ? Math.round(s.latencyMs) + " ms / " + Math.round(s.fullLatencyMs) + " ms full" : "--");
  setText("vJitter", s.jitterReady ? Math.round(s.jitterMs) + " ms" : "--");
  setText("vSuccess", s.metricSampleCount ? Math.round(s.metricSuccessRate) + "% of " + s.metricSampleCount + " checks" : "--");
  renderResolverStatus(state.dns || {});
  var destination = s.destination || {};
  note("remoteResponseNote", destination.message ? "Website response: " + destination.message + (destination.checkedAt ? " (" + destination.checkedAt + ")" : "") : "", "warn");

  var notes = [];
  if (s.browserConnected) notes.push("Browser traffic is flowing through the proxy.");
  else if (s.running) notes.push("Waiting for the browser: set its proxy to " + (s.browserAddress || "127.0.0.1:5555") + ".");
  if (s.certRejects > 0) notes.push(s.certRejects + " browser request(s) rejected the certificate - install it from the Certificate tab.");
  if (s.metricError) notes.push((s.standalone ? "Last fronting error: " : "Last relay error: ") + String(s.metricError).slice(0, 160));
  setText("healthNote", notes.join(" "));

  /* throughput */
  var now = performance.now();
  if (state.lastAt && now - state.lastAt >= 1500) {
    var dt = (now - state.lastAt) / 1000;
    var sent = Number(s.sentBytes) || 0, recv = Number(s.receivedBytes) || 0;
    if (state.lastBytes) {
      state.upRate = Math.max(0, (sent - state.lastBytes.sent) / dt);
      state.downRate = Math.max(0, (recv - state.lastBytes.recv) / dt);
    }
    state.lastBytes = { sent: sent, recv: recv };
    state.lastAt = now;
  } else if (!state.lastAt) {
    state.lastBytes = { sent: Number(s.sentBytes) || 0, recv: Number(s.receivedBytes) || 0 };
    state.lastAt = now;
  }
  setText("vUp", fmtRate(state.upRate));
  setText("vDown", fmtRate(state.downRate));
  var scale = Math.max(65536, state.upRate, state.downRate);
  $("barUp").style.width = Math.min(100, (state.upRate / scale) * 100) + "%";
  $("barDown").style.width = Math.min(100, (state.downRate / scale) * 100) + "%";

  /* certificate */
  renderCA(ca, s);
  setText("proxyAddr", s.browserAddress || ($("browserIP").value + ":" + $("browserPort").value));
  setText("wizProxyAddr", s.browserAddress || ($("browserIP").value + ":" + $("browserPort").value));
  setText("systemProxyStatus", s.systemProxyMessage || (s.systemProxyEnabled ? "Connected" : "Not connected"));
  $("systemProxyBtn").disabled = changing || (!s.running && !s.systemProxyEnabled);
  $("systemProxyBtn").textContent = s.systemProxyEnabled ? "Disconnect Windows proxy" : "Connect Windows proxy";
  $("systemProxyBtn").classList.toggle("danger", !!s.systemProxyEnabled);
  maybeShowWizard(ca);
}

function renderCA(ca, s) {
  var exists = !!ca.caExists;
  setChip("certChip", exists ? (ca.caUploaded ? "uploaded pair" : "generated") : "missing", exists ? "ok" : "bad");
  setText("certSubject", ca.caSubject || "--");
  setText("certFp", ca.caFingerprint || "--");
  setText("certPath", ca.caPath || "--");
  setText("wizCertState", exists ? (ca.caPath || "ready") : "missing");
  var expiry = "--";
  if (ca.caExpires) {
    var date = new Date(ca.caExpires);
    var days = Math.floor((date - Date.now()) / 86400000);
    expiry = date.toLocaleDateString() + (days < 0 ? " (expired)" : " (in " + days + " days)");
  }
  setText("certExpiry", expiry);
  var short = exists ? ((ca.caSubject || "certificate") + " · " + (ca.caFingerprint || "").slice(0, 16) + "…") : "not generated yet";
  setText("certShort", short);
  setText("certNote", exists ? (ca.caNotice || ca.caInstallHint || "") : "No certificate yet. Generate one here, or upload a pair you already trust.");
  $("installCertBtn").disabled = !exists;
  $("forgetPairBtn").disabled = !ca.caUploaded;
  $("regenCertBtn").disabled = !exists || !!s.running || !!state.lifecycleBusy;
  $("genCertBtn").disabled = !!s.running || !!state.lifecycleBusy;
  $("uploadPairBtn").disabled = !!s.running || !!state.lifecycleBusy;
  if (!exists) setChip("certChip", "missing", "bad");
}

/* ---------- exit IP ---------- */
function refreshIP() {
  if (state.ipBusy) return;
  state.ipBusy = true;
  var settings = formSettings();
  var locked = settings.networkMode !== "auto" || !!(state.network || {}).restricted;
  setText("ipNote", "Measuring...");
  var direct = Promise.resolve();
  if (locked) setText("ipDirect", "disabled while route is locked");
  else direct = api("/api/public-ip", { route: "direct", settings: settings }).then(function (result) {
    setText("ipDirect", result.ip);
  }).catch(function () { setText("ipDirect", "unavailable"); });
  var relayed = api("/api/public-ip", { route: "vpn", settings: settings }).then(function (fronted) {
      setText("ipFronted", fronted.ip);
      setText("ipNote", fronted.via === "fronting" ? "Exit IP measured through Domain fronting only: " + fronted.ip + ". The relay VPN is stopped." : "Exit IP measured through Apps Script + Worker: " + fronted.ip + ". The Google entry IP is shown separately in Radar.");
    }).catch(function (error) {
      setText("ipFronted", "failed");
      setText("ipNote", (state.standalone ? "Domain fronting" : "Relay") + " exit-IP lookup failed: " + error.message);
    });
  return Promise.all([direct, relayed]).then(function () { state.ipBusy = false; });
}

/* ---------- actions ---------- */
function browsingAction(path, payload, noteId) {
  if (state.lifecycleBusy) return Promise.resolve();
  state.lifecycleBusy = true;
  renderStatus(state.status || {});
  return post(path, payload).then(function (result) {
    if (result.settings) fillForm(result.settings);
    note(noteId, result.message, "ok");
    if (result.persisted === false) uiLog("Settings could not be persisted while starting.");
    state.measured = {};
  }).catch(function (error) {
    note(noteId, error.message, "bad");
  }).then(refresh).then(function () {
    state.lifecycleBusy = false;
    renderStatus(state.status || {});
  });
}
function startProxy() {
  return browsingAction("/api/start", formSettings(), "relayNote");
}
function stopProxy() {
  return browsingAction("/api/stop", {}, "relayNote");
}
$("startBtn").addEventListener("click", startProxy);
$("stopBtn").addEventListener("click", stopProxy);
$("systemProxyBtn").addEventListener("click", function () {
  var enable = $("systemProxyBtn").textContent.indexOf("Connect") === 0;
  browsingAction("/api/system-proxy", { enabled: enable }, "systemProxyNote");
});
$("quitBtn").addEventListener("click", function () {
  if (state.lifecycleBusy) return;
  if (!confirm("Close MedoFront Bridge? The proxy stops and the control panel closes.")) return;
  post("/api/quit").then(function () {
    document.body.innerHTML = "<div style='display:grid;place-items:center;height:100vh;font:15px system-ui;color:#8e99ad'>MedoFront Bridge closed. You can shut this tab.</div>";
  }).catch(function (error) { alert(error.message); });
});
$("refreshIpBtn").addEventListener("click", refreshIP);
$("refreshLogsBtn").addEventListener("click", refreshLogs);
$("autoLogsBtn").addEventListener("click", function () {
  state.autoLogs = !state.autoLogs;
  $("autoLogsBtn").textContent = "Auto: " + (state.autoLogs ? "on" : "off");
  $("autoLogsBtn").setAttribute("aria-pressed", state.autoLogs ? "true" : "false");
  if (state.autoLogs) refreshLogs();
});
function copyText(text, btn, label) {
  var done = function () { btn.textContent = "Copied"; setTimeout(function () { btn.textContent = label; }, 1500); };
  if (navigator.clipboard && navigator.clipboard.writeText) { navigator.clipboard.writeText(text).then(done, function () { }); return; }
  var area = document.createElement("textarea");
  area.value = text; area.setAttribute("readonly", ""); area.style.position = "fixed"; area.style.opacity = "0";
  document.body.appendChild(area); area.select();
  try { document.execCommand("copy"); done(); } catch (e) { }
  document.body.removeChild(area);
}
$("copyProxyBtn").addEventListener("click", function () { copyText($("proxyAddr").textContent || "127.0.0.1:5555", $("copyProxyBtn"), "Copy"); });
$("copyLogsBtn").addEventListener("click", function () {
  var text = $("logBox").textContent || "";
  var done = function () { $("copyLogsBtn").textContent = "Copied"; setTimeout(function () { $("copyLogsBtn").textContent = "Copy"; }, 1500); };
  if (navigator.clipboard && navigator.clipboard.writeText) { navigator.clipboard.writeText(text).then(done, function () { }); return; }
  var area = document.createElement("textarea");
  area.value = text; area.setAttribute("readonly", ""); area.style.position = "fixed"; area.style.opacity = "0";
  document.body.appendChild(area); area.select();
  try { document.execCommand("copy"); done(); } catch (e) { }
  document.body.removeChild(area);
});

/* fronting */
$("detectNetworkBtn").addEventListener("click", function () {
  var button = this; button.disabled = true;
  post("/api/network/check", { mode: "auto", full: true }).then(function(result) { state.settings.networkMode = "auto"; state.settings.blackoutMode = false; note("blackoutNote", result.message, "ok"); refreshExtras(); }).catch(function(error) { note("blackoutNote", error.message, "bad"); }).then(function(){button.disabled=false;});
});
$("saveFrontBtn").addEventListener("click", function () {
  post("/api/settings/save", formSettings()).then(function (result) { note("frontNote", result.message, "ok"); })
    .catch(function (error) { note("frontNote", error.message, "bad"); });
});
$("flushDnsBtn").addEventListener("click", function () {
  var btn = $("flushDnsBtn");
  btn.disabled = true; btn.classList.add("busy");
  post("/api/dns/flush", {}).then(function (result) {
    note("dnsActionNote", result.message, "ok");
  }).catch(function (error) {
    note("dnsActionNote", error.message, "bad");
  }).then(function () { btn.disabled = false; btn.classList.remove("busy"); refresh(); });
});
$("goFrontingBtn").addEventListener("click", function () { showView("fronting"); });
$("goRelayBtn").addEventListener("click", function () { showView("relay"); });
$("testFrontBtn").addEventListener("click", function () {
  note("frontNote", "Fetching test websites through the fronting anchors...");
  $("testFrontBtn").disabled = true; $("testFrontBtn").classList.add("busy");
  post("/api/test", { mode: "fronting", settings: formSettings() }).then(function (result) {
    note("frontNote", result.message, result.ok ? "ok" : "bad");
  }).catch(function (error) {
    note("frontNote", error.message, "bad");
  }).then(function () { $("testFrontBtn").disabled = false; $("testFrontBtn").classList.remove("busy"); refresh(); });
});

/* backup & restore */
$("backupDownloadBtn").addEventListener("click", function () {
  note("backupNote", "Preparing the backup...");
  post("/api/settings/export", {}).then(function (result) {
    var blob = new Blob([JSON.stringify(result.export, null, 2)], { type: "application/json" });
    var url = URL.createObjectURL(blob);
    var a = document.createElement("a");
    a.href = url;
    a.download = "medofront-backup.json";
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
    note("backupNote", result.message, "ok");
  }).catch(function (error) { note("backupNote", error.message, "bad"); });
});
$("backupRestoreBtn").addEventListener("click", function () { $("backupFile").click(); });
$("backupFile").addEventListener("change", function () {
  var file = $("backupFile").files && $("backupFile").files[0];
  if (!file) return;
  if (!confirm("Restore settings and profiles from \"" + file.name + "\"? Current values are replaced; the running proxy is not restarted.")) {
    $("backupFile").value = "";
    return;
  }
  note("backupNote", "Restoring...");
  file.text().then(function (text) {
    var body;
    try {
      body = JSON.parse(text);
    } catch (error) {
      note("backupNote", "That file is not a MedoFront backup (expected JSON).", "bad");
      return null;
    }
    return post("/api/settings/import", body);
  }).then(function (result) {
    if (!result) return;
    note("backupNote", result.message, "ok");
    fillForm(result.settings);
    renderProfileOptions({ profiles: result.profiles, activeProfileID: result.activeProfileID });
    $("profileName").value = "";
    refresh();
  }).catch(function (error) { note("backupNote", error.message, "bad"); });
  $("backupFile").value = "";
});

/* radar */
var radarPoll = null;
function renderRadarHits(found, running) {
  var box = $("radarHits");
  state.radarFound = found || [];
  $("useBestIPsBtn").disabled = !state.radarFound.length;
  if (!found || !found.length) {
    box.innerHTML = running
      ? '<div class="radar-empty">No survivors yet — probing continues...</div>'
      : '<div class="radar-empty">No survivors yet. Start a scan; reachable Google edge IPs appear here, fastest first.</div>';
    return;
  }
  var html = "";
  found.forEach(function (hit, i) {
    html += '<div class="radar-hit"><span class="rank">#' + (i + 1) + '</span><span class="ip">' + esc(hit.ip) +
      '</span><span class="ms">' + Number(hit.latencyMs).toFixed(0) + ' ms</span>' +
      '<button class="btn ghost sm" type="button" data-radar-pin="' + esc(hit.ip) + '">Use this IP</button></div>';
  });
  box.innerHTML = html;
}
$("radarHits").addEventListener("click", function (event) {
  var target = event.target.closest("[data-radar-pin]");
  if (!target) return;
  var ip = target.getAttribute("data-radar-pin");
  pinRadarIPs([ip]);
});
function pinRadarIPs(ips) {
  var candidates = (ips || []).slice(0, 5);
  if (!candidates.length) { note("blackoutNote", "Run Radar and wait for at least one verified edge.", "bad"); return; }
  post("/api/radar/pin", { ips: candidates, sni: "www.google.com" }).then(function (result) {
    fillForm(result.settings);
    note("blackoutNote", result.message, "ok");
    note("radarNote", "Selected " + candidates.length + " verified edge candidate(s). New relay connections use them immediately.", "ok");
    showView("blackout");
    refresh();
  }).catch(function (error) { note("radarNote", error.message, "bad"); });
}
$("useBestIPsBtn").addEventListener("click", function () {
  pinRadarIPs(state.radarFound.slice(0, 5).map(function (hit) { return hit.ip; }));
});
function renderRadar(snap) {
  var total = snap.total || 0, done = snap.done || 0;
  var running = !!snap.running;
  $("radarStartBtn").disabled = running;
  $("radarStopBtn").disabled = !running;
  $("radarDish").classList.toggle("sweeping", running);
  var pct = total > 0 ? Math.min(100, Math.round((done / total) * 100)) : 0;
  $("radarBar").style.width = pct + "%";
  setText("radarCount", running
    ? ("Probing " + done + " / " + total + " candidates...")
    : (done > 0 ? (done + " probed. ") : "Idle. ") + (total > 0 ? "" : "Empty ranges use the built-in Google edge list."));
  renderRadarHits(snap.found, running);
  if (!running && radarPoll) {
    clearInterval(radarPoll);
    radarPoll = null;
    if (snap.message) note("radarNote", snap.message, snap.found && snap.found.length ? "ok" : "");
  }
}
function pollRadar() {
  return api("/api/radar/status").then(renderRadar).catch(function () { });
}
$("radarStartBtn").addEventListener("click", function () {
  var cidrs = $("radarRanges").value.trim();
  var sni = $("radarSNI").value.trim() || "www.google.com";
  note("radarNote", "Scanning... reachable edges appear below as they answer.", "");
  post("/api/radar/start", { cidrs: cidrs, sni: sni }).then(function () {
    if (radarPoll) clearInterval(radarPoll);
    radarPoll = setInterval(pollRadar, 800);
    pollRadar();
  }).catch(function (error) { note("radarNote", error.message, "bad"); });
});
$("radarStopBtn").addEventListener("click", function () {
  post("/api/radar/stop", {}).then(function (result) {
    note("radarNote", result.message, "");
    pollRadar();
  }).catch(function (error) { note("radarNote", error.message, "bad"); });
});
pollRadar();

/* relay */
$("showKeyBtn").addEventListener("click", function () {
  var input = $("authKey");
  var showing = input.type === "text";
  input.type = showing ? "password" : "text";
  $("showKeyBtn").textContent = showing ? "Show" : "Hide";
});
$("testRelayBtn").addEventListener("click", function () {
  note("relayNote", "Testing the full path: fronting, Apps Script, Worker...");
  $("testRelayBtn").disabled = true; $("testRelayBtn").classList.add("busy");
  post("/api/test", { mode: "relay", settings: formSettings() }).then(function (result) {
    note("relayNote", result.message, result.ok ? "ok" : "bad");
  }).catch(function (error) {
    note("relayNote", error.message, "bad");
  }).then(function () { $("testRelayBtn").disabled = false; $("testRelayBtn").classList.remove("busy"); refresh(); });
});
$("saveRelayBtn").addEventListener("click", function () {
  post("/api/settings/save", formSettings()).then(function (result) { note("settingsNote", result.message, "ok"); })
    .catch(function (error) { note("settingsNote", error.message, "bad"); });
});
$("reloadBtn").addEventListener("click", function () { location.reload(); });
function profileAction(path, payload, apply) {
  if (state.profileBusy) return Promise.resolve();
  state.profileBusy = true;
  ["profileSelect", "saveProfileBtn", "deleteProfileBtn"].forEach(function(id) { $(id).disabled = true; });
  return post(path, payload).then(apply).catch(function(error) {
    $("profileSelect").value = state.activeProfileID || BUILT_IN;
    note("settingsNote", error.message, "bad");
  }).then(function() {
    state.profileBusy = false;
    ["profileSelect", "saveProfileBtn", "deleteProfileBtn"].forEach(function(id) { $(id).disabled = false; });
  });
}
$("saveProfileBtn").addEventListener("click", function () {
  profileAction("/api/profiles/save", { id: $("profileSelect").value, name: $("profileName").value, settings: formSettings() },
    function (result) { renderProfileOptions(result); note("settingsNote", result.message, "ok"); });
});
$("deleteProfileBtn").addEventListener("click", function () {
  var id = $("profileSelect").value;
  if (id === BUILT_IN) { note("settingsNote", "The built-in entry is not a saved profile.", "bad"); return; }
  if (!confirm("Delete this saved profile?")) return;
  profileAction("/api/profiles/delete", { id: id }, function (result) {
    renderProfileOptions(result); note("settingsNote", result.message, "ok");
  });
});
$("profileSelect").addEventListener("change", function () {
  var id = $("profileSelect").value;
  if (state.profileBusy) { $("profileSelect").value = state.activeProfileID || BUILT_IN; return; }
  profileAction("/api/profiles/select", { id: id }, function (result) {
    var profile = result.profile;
    state.activeProfileID = result.activeProfileID;
    state.settings = Object.assign({}, state.settings || {}, { gasURL: profile.gasURL, authKey: profile.authKey });
    $("gasURL").value = profile.gasURL || "";
    $("authKey").value = profile.authKey || "";
    $("wizGasURL").value = profile.gasURL || "";
    $("wizAuthKey").value = profile.authKey || "";
    $("profileName").value = result.profile.name || "";
    note("settingsNote", "Loaded profile " + result.profile.name + ".", "ok");
  });
});

/* certificate */
$("genCertBtn").addEventListener("click", function () {
  note("genNote", "Generating...");
  $("genCertBtn").classList.add("busy"); $("genCertBtn").disabled = true;
  post("/api/ca/generate", { commonName: $("certCN").value.trim() }).then(function (result) {
    note("genNote", result.message, "ok");
  }).catch(function (error) { note("genNote", error.message, "bad"); }).then(function () { $("genCertBtn").classList.remove("busy"); $("genCertBtn").disabled = false; refresh(); });
});
$("regenCertBtn").addEventListener("click", function () {
  if (!confirm("Generate a new certificate? Your browser must trust the new one before HTTPS works again.")) return;
  post("/api/ca/generate", { commonName: $("certCN").value.trim() }).then(function (result) {
    note("certNote", result.message, "ok");
  }).catch(function (error) { note("certNote", error.message, "bad"); }).then(refresh);
});
$("installCertBtn").addEventListener("click", function () {
  note("certNote", "Installing the certificate...");
  post("/api/ca/install").then(function (result) { note("certNote", result.message, "ok"); })
    .catch(function (error) { note("certNote", error.message, "bad"); });
});
$("uploadPairBtn").addEventListener("click", function () {
  var cert = $("upCert").files[0], key = $("upKey").files[0];
  if (!cert || !key) { note("uploadNote", "Select both the certificate and its private key.", "bad"); return; }
  var form = new FormData();
  form.append("caCert", cert); form.append("caKey", key);
  note("uploadNote", "Uploading...");
  fetch("/api/ca/upload", { method: "POST", body: form }).then(function (response) {
    return response.json();
  }).then(function (result) {
    if (!result.ok) throw new Error(result.message);
    note("uploadNote", result.message, "ok");
    refresh();
  }).catch(function (error) { note("uploadNote", error.message, "bad"); });
});
$("forgetPairBtn").addEventListener("click", function () {
  post("/api/ca/forget").then(function (result) { note("uploadNote", result.message, "ok"); refresh(); })
    .catch(function (error) { note("uploadNote", error.message, "bad"); });
});

/* theme */
$("themeBtn").addEventListener("click", function () {
  var next = document.documentElement.getAttribute("data-theme") === "dark" ? "light" : "dark";
  document.documentElement.setAttribute("data-theme", next);
  $("themeBtn").textContent = next === "dark" ? "Light theme" : "Dark theme";
  $("themeBtn").setAttribute("aria-pressed", next === "light" ? "true" : "false");
  try { localStorage.setItem("medofront-theme", next); } catch (e) { }
});
(function () {
  var saved = null;
  try { saved = localStorage.getItem("medofront-theme"); } catch (e) { }
  if (saved) { document.documentElement.setAttribute("data-theme", saved); $("themeBtn").textContent = saved === "dark" ? "Light theme" : "Dark theme"; $("themeBtn").setAttribute("aria-pressed", saved === "light" ? "true" : "false"); }
})();

/* ---------- logs ---------- */
function refreshLogs() {
  api("/api/logs").then(function (data) {
    var box = $("logBox");
    var atBottom = box.scrollTop + box.clientHeight >= box.scrollHeight - 24;
    box.textContent = (data.lines || []).join("\n") || "No log lines yet.";
    if (atBottom) box.scrollTop = box.scrollHeight;
  }).catch(function () { });
}

/* ---------- wizard ---------- */
var wiz = { step: 1, mode: "gen", caReady: false, dismissed: false };
function showWizardStep(step) {
  wiz.step = step;
  var focusTarget = step === 1 ? $("wizCADo") : step === 2 ? $("wizRelayNext") : $("wizStart");
  if (focusTarget) setTimeout(function () { focusTarget.focus(); }, 80);
  $("wizCA").style.display = step === 1 ? "" : "none";
  $("wizRelay").style.display = step === 2 ? "" : "none";
  $("wizGo").style.display = step === 3 ? "" : "none";
  $("stepCA").className = step === 1 ? "on" : "";
  $("stepRelay").className = step === 2 ? "on" : "";
  $("stepGo").className = step === 3 ? "on" : "";
  $("wizard").classList.add("show");
}
function maybeShowWizard(ca) {
  if (wiz.dismissed) return;
  if (ca && ca.caExists) {
    wiz.caReady = true;
    if (wiz.step === 1 && $("wizard").classList.contains("show")) {
      $("wizBanner").textContent = "Certificate ready: " + (ca.caPath || "") + ". Install it in your browser so HTTPS stops warning.";
      $("wizCADo").style.display = "none";
      $("wizFiles").style.display = "none";
      $("wizCANext").style.display = "";
    }
    return;
  }
  if (!$("wizard").classList.contains("show") && !state.running) {
    $("wizBanner").textContent = "No certificate is installed yet. MedoFront can create one for you.";
    showWizardStep(1);
  }
}
$("optGen").addEventListener("click", function () {
  wiz.mode = "gen";
  $("optGen").classList.add("on"); $("optUp").classList.remove("on");
  $("wizFiles").style.display = "none";
  $("wizCADo").textContent = "Generate certificate";
});
$("optUp").addEventListener("click", function () {
  wiz.mode = "up";
  $("optUp").classList.add("on"); $("optGen").classList.remove("on");
  $("wizFiles").style.display = "";
  $("wizCADo").textContent = "Upload pair";
});
$("wizCADo").addEventListener("click", function () {
  if (wiz.mode === "gen") {
    note("wizNote", "Generating...");
    post("/api/ca/generate", {}).then(function (result) {
      note("wizNote", "Certificate generated. Install it now, or continue and do it later.", "ok");
      $("wizCADo").style.display = "none";
      $("wizCANext").style.display = "";
      refresh();
    }).catch(function (error) { note("wizNote", error.message, "bad"); });
    return;
  }
  var cert = $("wizCert").files[0], key = $("wizKey").files[0];
  if (!cert || !key) { note("wizNote", "Select both files.", "bad"); return; }
  var form = new FormData();
  form.append("caCert", cert); form.append("caKey", key);
  note("wizNote", "Uploading...");
  fetch("/api/ca/upload", { method: "POST", body: form }).then(function (r) { return r.json(); }).then(function (result) {
    if (!result.ok) throw new Error(result.message);
    note("wizNote", "Pair accepted.", "ok");
    $("wizCADo").style.display = "none";
    $("wizCANext").style.display = "";
    refresh();
  }).catch(function (error) { note("wizNote", error.message, "bad"); });
});
$("wizCANext").addEventListener("click", function () { showWizardStep(2); });
$("wizSkip").addEventListener("click", function () { showWizardStep(2); });
$("wizRelayBack").addEventListener("click", function () { showWizardStep(1); });
$("wizRelaySave").addEventListener("click", function () {
  var settings = formSettings();
  settings.gasURL = $("wizGasURL").value.trim();
  settings.authKey = $("wizAuthKey").value;
  settings.frontID = $("wizFrontID").value;
  $("gasURL").value = settings.gasURL; $("authKey").value = settings.authKey; $("frontID").value = settings.frontID;
  note("wizRelayNote", "Saving and testing the relay...");
  post("/api/settings/save", settings).then(function () {
    return post("/api/test", { mode: "relay", settings: settings });
  }).then(function (result) {
    note("wizRelayNote", result.message, result.ok ? "ok" : "bad");
    if (result.ok) showWizardStep(3);
  }).catch(function (error) { note("wizRelayNote", error.message, "bad"); });
});
$("wizRelayNext").addEventListener("click", function () {
  var settings = formSettings();
  settings.gasURL = $("wizGasURL").value.trim();
  settings.authKey = $("wizAuthKey").value;
  settings.frontID = $("wizFrontID").value;
  $("gasURL").value = settings.gasURL; $("authKey").value = settings.authKey; $("frontID").value = settings.frontID;
  post("/api/settings/save", settings).then(function () { showWizardStep(3); })
    .catch(function (error) { note("wizRelayNote", error.message, "bad"); });
});
$("wizInstall").addEventListener("click", function () {
  note("wizGoNote", "Installing the certificate...");
  post("/api/ca/install").then(function (result) { note("wizGoNote", result.message, "ok"); })
    .catch(function (error) { note("wizGoNote", error.message, "bad"); });
});
$("wizClose").addEventListener("click", function () { wiz.dismissed = true; $("wizard").classList.remove("show"); });
$("wizStart").addEventListener("click", function () {
  wiz.dismissed = true;
  $("wizard").classList.remove("show");
  startProxy();
  showView("overview");
});

document.addEventListener("keydown", function (e) {
  if (e.key === "Escape" && $("wizard").classList.contains("show")) {
    wiz.dismissed = true;
    $("wizard").classList.remove("show");
  }
});

/* ---------- polling ---------- */
function refresh() {
  var generation = state.statusGeneration = (state.statusGeneration || 0) + 1;
  return api("/api/status").then(function (status) { if (generation === state.statusGeneration) renderStatus(status); }).catch(function (error) {
    note("healthNote", "Status error: " + error.message, "bad");
  });
}
renderFrontOptions();
renderProfileOptions({ profiles: boot.profiles || [], activeProfileID: boot.activeProfileID });
fillForm(boot.settings);
if (boot.settings) $("profileName").value = "";
refresh();
refreshLogs();
setText("ipNote", "Press \"Refresh exit IP\" to measure the direct and fronted exit addresses.");
setInterval(refresh, 2000);
setInterval(function () { if (state.autoLogs && $("view-logs").classList.contains("show")) refreshLogs(); }, 3000);

/* Extended services. DNS and provider requests are relayed by the backend. */
function renderResolverStatus(dns) {
  var standalone = !!state.standalone;
  var error = dns.lastError || "";
  var source = dns.lastSource || "No DNS lookup yet";
  var usedRelay = Number(dns.relayQueries || 0) > 0;
  setText("dnsRoute", standalone ? "Browsing: saved cache → fronted DoH; relay DNS is stopped. Mini DNS listener: saved answers only." : "Persistent cache → Apps Script → Worker → DoH");
  setText("dnsProvider", standalone ? (dns.activeDoH || "dns.google (8.8.8.8 / 8.8.4.4), cloudflare-dns.com fallback") : (dns.configuredDoH || (state.settings || {}).preferredDoH || "Loading..."));
  setText("dnsDestination", standalone ? "New browsing/CDN names use fronted DoH; video streams use the video CDN" : (dns.destinationDNS || "Remote Worker fetch; no client DNS lookup for websites"));
  setText("dnsLastSource", source);
  setText("dnsCacheHits", dns.cacheHits || 0);
  setText("vDohQueries", dns.relayQueries || 0);
  setText("vDohFailures", dns.relayFailures || 0);
  setText("vDnsCache", dns.count || 0);
  setDot("dotDoH", error ? "warn" : standalone ? (dns.frontedQueries ? "ok" : "") : usedRelay ? "ok" : "");
  setText("vDoh", standalone ? "Saved cache / fronted DoH; relay stopped" : error ? "Last relayed DNS query failed; see DNS details" : "Saved cache / relayed DoH; no direct DNS");
  setChip("dohChip", error ? "last lookup failed" : standalone ? "fronted DoH" : usedRelay ? "relayed" : "cache / relay (not queried)", error ? "warn" : usedRelay && !standalone ? "ok" : "");
  note("dnsNote", standalone ? "Browsing resolves new names through fronted DoH. Bulk cache refresh and provider tests resume with the relay VPN. If fronted DNS is unavailable, existing saved answers remain usable." : (error ? "Last relay DNS error: " + error : "Saved answers are used first. New answers travel through Apps Script and the Worker; the system resolver is not a fallback."), error ? "warn" : "");
  setText("dnsSaved", (dns.count || 0) + " saved / " + (dns.seedDomains || 0) + " domains");
  setText("dnsListener", (dns.listener || "Not bound") + (dns.listening ? " / listening (UDP and TCP)" : " / not listening"));
  note("dnsListenerNotice", dns.listenerError || dns.listenerNotice || "", dns.listenerError ? "bad" : "warn");
  setText("dnsRefreshState", (dns.refreshing ? "Refreshing through relay..." : (dns.lastRefresh || "No refresh completed yet")) + (dns.saveError ? " / Save failed: " + dns.saveError : ""));
}
function serviceAction(button, action, noteId) {
  button.disabled = true;
  return action().then(function(result) { note(noteId, result.message || "Done", "ok"); return result; }).catch(function(error) { note(noteId, error.message, "bad"); }).then(function(result) { button.disabled = false; return result; });
}
function refreshExtras() {
  return api("/api/dashboard").then(function(data) {
    var net = data.network || {}, dns = data.dns || {}, usage = data.usage || {};
    state.network = net;
    state.dns = dns;
    if (Array.isArray(data.googleEdgeIPs)) state.googleEdgeIPs = data.googleEdgeIPs.slice(0, 5);
    setText("networkState", (net.mode || "auto") + " / " + (net.state || "unknown") + (net.checking ? " / checking" : ""));
    setText("networkMessage", net.message || "Waiting for detection");
    renderResolverStatus(dns);
    setText("usageSummary", "UTC day: " + (usage.day || "") + "\nApps Script attempts: " + (usage.gasAttempts || 0) + " / remaining local budget: " + (usage.gasRemaining == null ? "unknown" : usage.gasRemaining) + "\nWorker responses observed: " + (usage.workerResponses || 0) + " / remaining local budget: " + (usage.workerRemaining == null ? "unknown" : usage.workerRemaining) + "\n" + (usage.source || "") + (usage.saveError ? "\nSave error: " + usage.saveError : ""));
    var urls = data.history || []; var old = $("relayHistory").value;
    var html = '<option value="">Choose a previous URL...</option>' + urls.map(function(u) { return '<option value="' + esc(u) + '">' + esc(u) + '</option>'; }).join("");
    if ($("relayHistory").innerHTML !== html) { $("relayHistory").innerHTML = html; $("relayHistory").value = old; }
    if (!$("preferredDoH").options.length) { $("preferredDoH").innerHTML = (data.providers || []).map(function(u) { return '<option value="' + esc(u) + '">' + esc(u) + '</option>'; }).join(""); $("preferredDoH").value = (state.settings || {}).preferredDoH || "https://cloudflare-dns.com/dns-query"; }
  }).catch(function(error) { note("blackoutNote", error.message, "bad"); });
}
$("listenerStartBtn").addEventListener("click", startProxy); $("listenerStopBtn").addEventListener("click", stopProxy);
$("relayHistory").addEventListener("change", function() { if (this.value) $("gasURL").value = this.value; });
var rememberTimer;
function rememberEnteredRelay() { clearTimeout(rememberTimer); rememberTimer = setTimeout(function() { var u = $("gasURL").value.trim(); if (/^https:\/\/[^/]+\/.*\/exec$/.test(u)) post("/api/relay/remember", {url:u}).then(refreshExtras).catch(function(){}); }, 500); }
$("gasURL").addEventListener("input", rememberEnteredRelay); $("gasURL").addEventListener("paste", function() { setTimeout(rememberEnteredRelay,0); });
$("dnsRefreshBtn").addEventListener("click", function() { serviceAction(this,function() { return post("/api/dns/refresh"); },"dnsStoreNote"); });
$("dnsWindowsBtn").addEventListener("click", function() { serviceAction(this,function() { return post("/api/dns/windows"); },"dnsStoreNote").then(refreshExtras); });
$("dnsExportBtn").addEventListener("click", function() { location.href = "/api/dns/export"; });
$("dnsImportBtn").addEventListener("click", function() { $("dnsImportFile").click(); }); $("dnsBrowserBtn").addEventListener("click", function() { $("dnsBrowserFile").click(); });
function importDNSFile(input,path) { var file = input.files[0]; if (!file) return; if (file.size > 7 * 1024 * 1024) { note("dnsStoreNote","Import must be smaller than 7 MiB.","bad"); return; } file.text().then(function(text) { return post(path,JSON.parse(text)); }).then(function(result) { note("dnsStoreNote",result.message,"ok"); refreshExtras(); }).catch(function(error) { note("dnsStoreNote",error.message,"bad"); }); input.value = ""; }
$("dnsImportFile").addEventListener("change", function() { importDNSFile(this,"/api/dns/import"); }); $("dnsBrowserFile").addEventListener("change", function() { importDNSFile(this,"/api/dns/browser"); });
$("dnsRecordsBtn").addEventListener("click", function() { api("/api/dns/status").then(function(data) { setText("dnsRecords",JSON.stringify(data.records,null,2)); }).catch(function(e){note("dnsStoreNote",e.message,"bad");}); });
$("dnsProvidersBtn").addEventListener("click", function() { serviceAction(this,function() { return post("/api/dns/test-providers"); },"dnsStoreNote").then(function(data) { if(data) setText("dnsProviderResults",data.providers.map(function(p) { return (p.ok ? "PASS " : "FAIL ") + p.url + " / " + Math.round(p.latencyMs) + " ms" + (p.error ? " / " + p.error : ""); }).join("\n")); }); });
$("dnsProviderSaveBtn").addEventListener("click", function() { serviceAction(this,function() { return post("/api/dns/provider", {provider:$("preferredDoH").value}); },"dnsProviderNote").then(function(data) { if(data) { state.settings.preferredDoH=data.preferredDoH; refreshExtras(); } }); });
function runDiagnostics() { showView("diagnostics"); serviceAction($("diagnosticsBtn"),function() { return post("/api/diagnostics",{target:$("diagnosticTarget").value.trim()}); },"diagnosticNote").then(function(data) { if(!data)return; $("diagnosticResults").innerHTML = (data.checks || []).map(function(c) { return '<div class="card"><b>' + esc(c.name) + ' / ' + esc(c.status) + '</b><p style="white-space:pre-wrap;overflow-wrap:anywhere">' + esc(c.message) + '</p></div>'; }).join(""); note("diagnosticNote",data.healthy ? "Checks passed" : "Some checks need attention; see results below.",data.healthy ? "ok" : "bad"); }); }
$("diagnosticsBtn").addEventListener("click",runDiagnostics); $("workerTestBtn").addEventListener("click",function() { post("/api/settings/save",formSettings()).then(runDiagnostics).catch(function(e){note("relayNote",e.message,"bad");}); });
$("saveAPIBtn").addEventListener("click",function() { var settings=formSettings(); serviceAction(this,function(){return post("/api/settings/save",settings);},"apiNote").then(function(result){if(result){state.settings=settings;refreshExtras();}}); });
document.querySelectorAll("[data-provider]").forEach(function(button) { button.addEventListener("click",function(){var b=this;serviceAction(b,function(){return post("/api/settings/save",formSettings()).then(function(){return post("/api/provider/query",{provider:b.getAttribute("data-provider"),action:b.getAttribute("data-action")});});},"apiNote").then(function(data){if(data)setText("providerOutput",JSON.stringify(data.result,null,2));});}); });
$("standaloneBtn").addEventListener("click",function(){browsingAction("/api/fronting/start",formSettings(),"frontNote");});
$("standaloneStopBtn").addEventListener("click",function(){browsingAction("/api/fronting/stop",{},"frontNote");});
refreshExtras(); setInterval(refreshExtras,5000);
</script>
</body>
</html>`

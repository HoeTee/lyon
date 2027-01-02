'use strict';
const $ = selector => document.querySelector(selector);
const bar = $('#bar'), input = $('input'), surface = $('#surface'), intro = $('#intro');
const box = $('#box'), badge = $('#badge'), pill = $('#pill');
const px = v => `${v}px`;
const place = (el,x,y) => Object.assign(el.style,{left:px(x),top:px(y)});
let state, hint, pointer, latest, probing = false, revision = 0, anchor, pressed, committing;
const call = (action,position,text) => window.__TAURI__.core.invoke('point_input', {
  action, generation:state?.generation, position, text
});
function monitor([x,y]) {
  const m = state.monitors.find(([a,b,w,h]) => x>=a && x<a+w && y>=b && y<b+h) || state.monitors[0];
  return m.map(v => v/devicePixelRatio);
}
function clear() {
  revision++;
  latest = pointer = anchor = null;
  pill.hidden = box.hidden = badge.hidden = true;
}
function updateHint() {
  if (!state) return;
  const bot = state.bots.find(b => b.id===state.bot) || state.bots[0];
  $('#bot').textContent = bot.name;
  input.placeholder = [`Message ${bot.name}`,'Hover anything, click to select','Tab to switch Bots'][hint%3];
}
setInterval(() => { hint++; updateHint(); },3200);
function render() {
  const voice = state.entry==='Voice', orange = state.entry==='Spotlight';
  document.body.classList.toggle('orange',orange);
  pill.textContent = orange ? 'Hover anything, click to select' : 'Click to add · Esc to cancel';
  bar.classList.toggle('voice',voice);
  bar.hidden = !state.mini || !intro.hidden;
  $('#bot').disabled = voice;
  hint = 0;
  updateHint();
  input.oninput();
  if (!bar.hidden && !voice) input.focus();
}
async function start() {
  const next = await call('state');
  if (!next || next.generation<=state?.generation) return;
  state = next; clear(); committing = false; input.value = '';
  const [x,y,w,h] = monitor(next.cursor);
  const [cx,cy]=next.cursor.map(v=>v/devicePixelRatio);
  place(bar,Math.max(x+250,Math.min(x+w-250,cx)),cy+140<y+h ? cy+100 : cy-100); place(intro,x+w/2,y+h/2);
  intro.hidden = state.entry!=='Spotlight' || localStorage.getItem('pac-intro')==='seen';
  $('#intro p').textContent = `Press ${state.keys} and point-and-chat to anything on your screen`;
  render();
  if (intro.hidden) { cursor(next.cursor); latest=next.cursor.map(Math.round); requestAnimationFrame(probe); }
}
function draw(candidate,drag=false) {
  box.hidden = !candidate; badge.hidden = !candidate || drag || !(candidate.app || candidate.name);
  if (!candidate) return;
  const [x,y,w,h] = candidate.rect.map(v => v/devicePixelRatio);
  place(box,x,y); box.style.width=px(w); box.style.height=px(h);
  if (!badge.hidden) {
    $('#badge b').textContent=candidate.app; $('#badge span').textContent=candidate.name;
    place(badge,Math.min(innerWidth-badge.offsetWidth,x),y>=36 ? y-35 : y+4);
  }
}
function position(e) { return [e.clientX,e.clientY].map(v => Math.round(v*devicePixelRatio)); }
function cursor(p) {
  const [a,b,w,h] = monitor(p), [x,y] = p.map(v => v/devicePixelRatio);
  pill.hidden=false;
  place(pill,x+pill.offsetWidth+18>a+w ? x-pill.offsetWidth-14 : x+14,
    y+pill.offsetHeight+22>b+h ? y-pill.offsetHeight-16 : y+18);
}
// Keep one UIA call in flight and coalesce pointer moves to the newest physical pixel.
async function probe() {
  if (probing || !latest || pointer || committing) return;
  probing=true;
  const p=latest, ticket=revision;
  latest=null;
  try {
    const candidate=await call('hover',p);
    if (ticket===revision) draw(candidate);
  } finally { probing=false; if (latest) requestAnimationFrame(probe); }
}
surface.onpointermove = e => {
  if (!state || !intro.hidden || committing) return;
  const p=position(e); cursor(p); revision++;
  if (!pointer) {
    const r=box.getBoundingClientRect();
    if (!box.hidden && (e.clientX<r.left || e.clientX>=r.right || e.clientY<r.top || e.clientY>=r.bottom)) draw(null);
    latest=p; requestAnimationFrame(probe); return;
  }
  const [, , , , scale]=monitor(anchor);
  if (pointer.drag || Math.hypot(p[0]-anchor[0],p[1]-anchor[1])>5*scale*devicePixelRatio) {
    if (!pointer.drag) pressed=pressed.then(()=>call('move',p));
    pointer.drag=true;
    draw({rect:[Math.min(p[0],anchor[0]),Math.min(p[1],anchor[1]),Math.abs(p[0]-anchor[0]),Math.abs(p[1]-anchor[1])]},true);
  }
};
surface.onpointerdown = e => {
  if (!state || !intro.hidden || pointer || committing || e.button!==0) return;
  e.preventDefault(); surface.setPointerCapture(e.pointerId); revision++; latest=null;
  anchor=position(e); cursor(anchor); pointer={id:e.pointerId,drag:false};
  pressed=call('press',anchor);
};
surface.onpointerup = async e => {
  if (pointer?.id!==e.pointerId) return;
  const p=position(e), gen=state.generation;
  committing=true; clear();
  try { await pressed; if (gen===state?.generation) await call('release',p); }
  finally { committing=false; }
};
surface.onpointerleave = () => { if (!pointer) clear(); };
surface.onpointercancel = () => call('dismiss');
document.oncontextmenu = e => e.preventDefault();
$('#continue').onclick = () => { localStorage.setItem('pac-intro','seen'); intro.hidden=true; render(); };
$('#settings').onclick = () => call('settings');
$('#close').onclick = () => call('dismiss');
$('#bot').onclick = async () => {
  if (state.entry==='Voice') return;
  const bots=state.bots, next=bots[(bots.findIndex(b=>b.id===state.bot)+1)%bots.length];
  await call('bot',null,next.id); state.bot=next.id; clear(); render();
};
async function toggleVoice(voice) {
  const gen=state.generation, next=await call(voice ? 'voice' : 'hangup');
  if (!next || gen!==state.generation) return;
  state.generation=next; state.entry=voice ? 'Voice' : 'Spotlight'; clear(); render();
}
$('#mic').onclick = () => toggleVoice(true);
$('#hangup').onclick = () => toggleVoice(false);
input.oninput = () => { $('#send').hidden=!input.value.trim(); $('#mic').hidden=!$('#send').hidden; };
$('#send').onclick = () => call('send',null,input.value);
document.onkeydown = e => {
  if (e.isComposing) return;
  if (e.key==='Escape') call('dismiss');
  if (!bar.hidden && e.key==='Tab') { e.preventDefault(); $('#bot').click(); }
  if (e.key==='Enter' && e.target===input && input.value.trim()) $('#send').click();
};
window.__TAURI__.event.listen('point://start',start).then(start);

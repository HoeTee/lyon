const avatar = document.querySelector('#avatar');
const outline = document.querySelector('#outline');
const eyes = document.querySelector('#eyes');
const dots = document.querySelector('#dots');
const body = document.querySelector('svg');
let target, movedAt = performance.now(), pointer;
let x = 0, y = 0, tilt = 0, scale = 1, morph = 0, previous = movedAt;

async function sample() {
  try {
    const next = await invoke('widget_frame');
    if (next && (!target || next.gazeX !== target.gazeX || next.gazeY !== target.gazeY || next.scale !== target.scale)) {
      movedAt = performance.now();
    }
    target = next;
  } finally { setTimeout(sample, pointer ? 12 : target ? 32 : 250); }
}

function animate(now) {
  requestAnimationFrame(animate);
  if (!target) return;
  const { anchor, size, bot, expression, clearance } = target;
  const idle = expression === 'Idle' || (expression === 'Normal' && now - movedAt > 3200);
  const rest = idle || now - movedAt > 1100;
  const dt = Math.min(80, now - previous);
  previous = now;
  const damp = (a,b) => a + (b-a) * (1-Math.exp(-dt/95));
  x = damp(x, rest ? idle ? -.35 : 0 : target.gazeX);
  y = damp(y, rest ? idle ? -.25 : 0 : target.gazeY);
  tilt = damp(tilt, rest ? 0 : target.tilt);
  scale = damp(scale, rest ? 1 : target.scale);
  morph = Math.min(1, Math.max(0, morph + (expression === 'ThinkingDots' ? 1 : -1) * dt/360));
  const fold = Math.min(1, morph * 1.6), spread = Math.max(0, (morph-.625)/.375);
  const shape = `${bot.shape}:${fold}`;
  if (outline.dataset.shape !== shape) {
    outline.setAttribute('d', silhouette(bot.shape, fold));
    outline.dataset.shape = shape;
  }
  // Keep the rotated silhouette inside the work area without moving its center.
  const angle = tilt * (1-fold), rad = angle * Math.PI/180;
  const c = Math.abs(Math.cos(rad)), s = Math.abs(Math.sin(rad));
  const fit = Math.min(scale, 2*clearance[0]/(size[0]*c+size[1]*s), 2*clearance[1]/(size[1]*c+size[0]*s));
  Object.assign(avatar.style, {
    left: `${anchor[0]}px`, top: `${anchor[1]}px`, width: `${size[0]}px`, height: `${size[1]}px`,
    visibility: 'visible', color: color(bot),
    transform: `translate(-50%,-50%) rotate(${angle}deg) scale(${fit})`
  });
  body.style.opacity = 1-spread;
  dots.style.opacity = spread;
  dots.style.transform = `scaleX(${spread})`;
  eyes.style.opacity = 1-fold;
  eyes.setAttribute('transform', `translate(${6*x} ${5*y}) scale(${size[0] / 60 === 1 ? 1 : 1.2} 1)`);
  const blink = idle && (now-movedAt) % 3400 < 380;
  const look = expression === 'VoiceHappy' ? 'happy' : blink ? 'squint' : idle ? 'narrow' : bot.eyes;
  const paths = {
    happy: 'M-13 2q4 -10 8 0M5 2q4 -10 8 0', squint: 'M-12 0h6M6 0h6',
    dot: 'M-9 0v.1M9 0v.1', narrow: 'M-9 -2v4M9 -2v4', pill: 'M-9 -5v10M9 -5v10'
  };
  eyes.setAttribute('stroke-width', ['happy','squint'].includes(look) ? 3.4 : 5);
  eyes.firstElementChild.setAttribute('d', paths[look] || paths.pill);
}

avatar.onpointerdown = e => {
  if (e.button !== 0) return;
  avatar.setPointerCapture(e.pointerId);
  pointer = { x:e.screenX, y:e.screenY, dragging:false, start:action('down') };
};
avatar.onpointermove = e => {
  if (pointer && Math.hypot(e.screenX-pointer.x,e.screenY-pointer.y) >= 5) pointer.dragging = true;
};
async function finish(e) {
  if (!pointer) return;
  const gesture = pointer;
  pointer = null;
  await gesture.start;
  await action(gesture.dragging ? 'up' : 'cancel');
  if (!gesture.dragging && e.type === 'pointerup') await action('pac');
}
avatar.onpointerup = avatar.onpointercancel = avatar.onlostpointercapture = finish;
document.oncontextmenu = e => { e.preventDefault(); if (avatar.contains(e.target)) action('menu'); };
sample();
requestAnimationFrame(animate);
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) avatar.animate([{opacity:0},{opacity:1}],{duration:200,easing:'ease-out'});
});

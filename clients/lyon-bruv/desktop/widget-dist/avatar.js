const { invoke } = window.__TAURI__.core;
const action = (action, id) => invoke('widget_action', { action, id });
const color = bot => /^#[\da-f]{6}$/i.test(bot.color) ? bot.color :
  bot.shape === 'star' ? '#64B6A6' : '#E06F2F';

// The same perimeter samples interpolate a capsule, circle or six petals into one dot.
function silhouette(shape, morph = 0) {
  const points = [];
  for (let i = 0; i < 96; i++) {
    const a = i * Math.PI / 48;
    const cos = Math.cos(a), sin = Math.sin(a);
    let radius = 1;
    if (shape === 'star') radius = .84 - .16 * Math.cos(6 * a);
    else if (shape !== 'circle') {
      const x = 30 * cos, y = 20 * sin, len = x*x + y*y;
      radius = Math.abs(x) <= 10 * Math.abs(sin) ? 1 / Math.abs(sin) :
        (10 * Math.abs(x) + Math.sqrt(100*x*x + 300*len)) / len;
    }
    points.push(`${cos * (30 * radius * (1-morph) + 7*morph)},${sin * (20 * radius * (1-morph) + 7*morph)}`);
  }
  return 'M' + points.join('L') + 'Z';
}

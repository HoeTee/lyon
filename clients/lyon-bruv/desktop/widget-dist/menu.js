async function refresh() {
  const { bots, selected, keys, enabled } = await action('list');
  document.querySelector('small').textContent = enabled ? keys.replace(/Space/i,'空格键') : '';
  document.querySelector('section').replaceChildren(...bots.map(bot => {
    const row = document.createElement('button');
    row.innerHTML = '<span></span><svg viewBox="-30 -28 60 56"><path fill="currentColor"/><path stroke="#161616" stroke-width="6" stroke-linecap="round" d="M-9 -5v10M9 -5v10"/></svg><strong></strong>';
    row.querySelector('span').textContent = selected === bot.id ? '✓' : '';
    row.querySelector('svg').style.color = color(bot);
    row.querySelector('path').setAttribute('d',silhouette(bot.shape));
    row.querySelector('strong').textContent = bot.name;
    row.onclick = () => action('bind',bot.id);
    return row;
  }));
}
document.querySelectorAll('[data-action]').forEach(button => button.onclick = () => action(button.dataset.action));
document.oncontextmenu = e => e.preventDefault();
document.onkeydown = e => { if (e.key === 'Escape') action('dismiss'); };
window.onfocus = refresh;
refresh();

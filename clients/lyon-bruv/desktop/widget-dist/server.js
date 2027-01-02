const { invoke } = window.__TAURI__.core;
const input = document.querySelector('input');
invoke('desktop_get_settings').then(s => input.value = s.server_url);
document.querySelector('form').onsubmit = async event => {
  event.preventDefault();
  try { await invoke('desktop_set_server_url', { url: input.value }); }
  catch (error) { document.querySelector('output').textContent = error; }
};

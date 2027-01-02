import { useEffect, useState } from 'react';
import { desktop, isDesktop, type DesktopSettings } from '../../bridge/desktop';
import { PreferenceSwitch } from './Preferences';

export function PointSettings({ zh }: { zh: boolean }) {
  const [settings, setSettings] = useState<DesktopSettings>();
  const [shortcut, setShortcut] = useState<string>();
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState(false);
  useEffect(() => {
    if (isDesktop()) void desktop.getSettings().then(setSettings).catch(() => setError(true));
  }, []);
  async function save(patch: Partial<DesktopSettings>) {
    setSaving(true); setError(false);
    try {
      await desktop.updateSettings(patch);
      setSettings(old => old && { ...old, ...patch });
      setShortcut(undefined);
    } catch { setError(true); }
    finally { setSaving(false); }
  }
  if (!isDesktop()) return null;
  const change = zh ? '更改快捷键' : 'Change shortcut';
  return <section>
    <h3 className="settings-heading">{zh ? '指向并对话' : 'Point and Chat'}</h3>
    {error && <p role="alert">{zh ? '无法应用桌面设置' : 'Could not apply desktop settings'}</p>}
    {settings && <div className="settings-card">
      <PreferenceSwitch label={zh ? '键盘快捷键' : 'Keyboard shortcut'} disabled={saving} checked={settings.keyboard_shortcut_enabled}
        toggle={() => save({ keyboard_shortcut_enabled: !settings.keyboard_shortcut_enabled })} />
      <div className="settings-line flex-wrap"><span>{zh ? '快捷键' : 'Shortcut keys'}</span>
        {shortcut === undefined ? <div className="flex items-center gap-2">
          {settings.shortcut_keys.split('+').map((key, i) => <span key={i}>{i > 0 && '+ '}<kbd>{key}</kbd></span>)}
          <button disabled={saving} onClick={() => setShortcut(settings.shortcut_keys)}>{change}</button>
        </div> : <form className="flex gap-2" onSubmit={e => { e.preventDefault(); void save({ shortcut_keys: shortcut.trim() }); }}>
          <input autoFocus aria-label={change} className="w-32 rounded border px-2" value={shortcut} onChange={e => setShortcut(e.target.value)} />
          <button disabled={saving || !shortcut.trim()}>{zh ? '保存' : 'Save'}</button>
          <button type="button" onClick={() => setShortcut(undefined)}>{zh ? '取消' : 'Cancel'}</button>
        </form>}
      </div>
      <PreferenceSwitch label={zh ? '在桌面显示 LyonBot' : 'Show LyonBot on desktop'} disabled={saving} checked={settings.show_on_desktop}
        toggle={() => save({ show_on_desktop: !settings.show_on_desktop })} />
      <PreferenceSwitch label={zh ? '登录时打开' : 'Open at login'} disabled={saving} checked={settings.open_at_login}
        toggle={() => save({ open_at_login: !settings.open_at_login })} />
      <PreferenceSwitch label={<>{zh ? '打开指向并对话时启动语音聊天' : 'Start a voice chat when Point and Chat opens'}
        <small className="block text-[var(--text-muted)]">{zh ? '指向屏幕上的内容，同时与助手语音对话' : 'Talk to your Bot hands-free while you point at things on your screen'}</small></>}
        disabled={saving} checked={settings.auto_voice_on_pac} toggle={() => save({ auto_voice_on_pac: !settings.auto_voice_on_pac })} />
    </div>}
  </section>;
}

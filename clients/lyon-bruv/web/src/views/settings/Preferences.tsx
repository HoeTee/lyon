import { useEffect, useId, useState, type ReactNode } from 'react';
import { toast } from 'sonner';
import type { Preferences } from '../../api/types';
import { useAppStore } from '../../state/store';

export function usePreferences() {
  const sync = useAppStore((s) => s.syncPreferences);
  return {
    saving: useAppStore((s) => s.savingPreferences),
    accentMode: useAppStore((s) => s.accentMode),
    languagePref: useAppStore((s) => s.languagePref),
    spellCheck: useAppStore((s) => s.spellCheck),
    timezone: useAppStore((s) => s.timezone),
    save: (patch: Partial<Preferences>) =>
      sync(patch).catch(() => {
        toast.error(useAppStore.getState().locale === 'zh-CN' ? '偏好保存失败' : 'Could not save preferences');
      }),
  };
}

export function PreferenceSwitch({
  label,
  checked,
  disabled,
  toggle,
}: {
  label: ReactNode;
  checked: boolean;
  disabled?: boolean;
  toggle: () => void;
}) {
  const id = useId();
  return (
    <div className="settings-line">
      <span id={id}>{label}</span>
      <button
        role="switch"
        aria-labelledby={id}
        aria-checked={checked}
        disabled={disabled}
        onClick={toggle}
        className="group flex h-6 w-10 shrink-0 rounded-full bg-black/20 p-0.5 transition-colors aria-checked:bg-[#386bd1] dark:bg-white/10 dark:aria-checked:bg-[#386bd1]"
      >
        <span className="size-5 rounded-full bg-white shadow-sm transition-transform group-aria-checked:translate-x-4" />
      </button>
    </div>
  );
}

export function MicrophonePicker({ zh }: { zh: boolean }) {
  const [inputs, setInputs] = useState<MediaDeviceInfo[]>([]);
  const id = useAppStore((s) => s.preferredMicrophoneId);
  useEffect(() => {
    const media = navigator.mediaDevices;
    if (!media?.enumerateDevices) return;
    let active = true;
    function refresh() {
      void media
        .enumerateDevices()
        .then((devices) => {
          if (active)
            setInputs(
              devices.filter((d) => d.kind === 'audioinput' && d.deviceId && d.deviceId !== 'default' && d.label),
            );
        })
        .catch(() => {
          if (active) setInputs([]);
        });
    }
    refresh();
    media.addEventListener?.('devicechange', refresh);
    return () => {
      active = false;
      media.removeEventListener?.('devicechange', refresh);
    };
  }, []);
  return (
    <label className="settings-line">
      {zh ? '麦克风' : 'Microphone'}
      <select
        className="truncate"
        style={{ maxWidth: '60%' }}
        value={id}
        onChange={(e) => useAppStore.getState().setPreferredMicrophoneId(e.target.value)}
      >
        <option value="">{zh ? '系统默认' : 'System default'}</option>
        {id && !inputs.some(d => d.deviceId === id) && <option value={id} disabled>{zh ? '所选麦克风不可用' : 'Selected microphone unavailable'}</option>}
        {inputs.map((d) => (
          <option key={d.deviceId} value={d.deviceId}>
            {d.label}
          </option>
        ))}
      </select>
    </label>
  );
}

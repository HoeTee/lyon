import type { PointContext } from '../api/types';

export interface DesktopSettings {
  keyboard_shortcut_enabled: boolean;
  shortcut_keys: string;
  show_on_desktop: boolean;
  open_at_login: boolean;
  auto_voice_on_pac: boolean;
  widget_bound_bot_id: string | null;
}

type WidgetBot = { id: string; name: string; color: string; shape: string; eyes: string };
type Expression = 'Normal' | 'Idle' | 'ThinkingDots' | 'VoiceHappy';
type CaptureMode = 'None' | 'MainWindowSelection' | 'DesktopPointAndChat' | 'DesktopVoice';
type Entry = 'composer' | 'spotlight' | 'voice';
type PickRequest = { requestId: string; entry: Entry; botId: string; accentColor: string };
type PickEnd = { requestId: string | null; entry?: Entry | Capitalize<Entry> | null };
export type DesktopTrigger = { botId: string; autoVoiceOnPac?: boolean };
export type PointSelection = {
  requestId: string | null; botId?: string | null; entry?: Entry | Capitalize<Entry>; selectionId?: string;
  context?: Record<string, unknown>; imageBytes?: number[]; imageBase64?: string;
  pngBytes?: number[]; pngBase64?: string; pointContext?: Record<string, unknown>;
};
type Events = {
  'desktop-pac': DesktopTrigger; 'desktop-voice': DesktopTrigger; 'desktop-settings': DesktopTrigger;
  'desktop-hangup': DesktopTrigger; 'desktop-message': { botId: string; text: string };
  'point://completed': PointSelection; 'point://cancelled': PickEnd; 'point://failed': PickEnd;
};
type Shell = {
  core?: { invoke<T>(command: string, args?: object): Promise<T> };
  event?: { listen<T>(name: string, receive: (event: { payload: T }) => void): Promise<() => void> };
};
const shell = () => typeof window === 'undefined' ? undefined : (window as Window & { __TAURI__?: Shell }).__TAURI__;
export const isDesktop = () => typeof shell()?.core?.invoke === 'function';
async function invoke<T = void>(command: string, args?: object) {
  const core = shell()?.core;
  if (!core?.invoke) throw new Error('Desktop unavailable');
  return core.invoke<T>(command, args);
}
export const desktop = {
  getInfo: () => invoke<{ name: string; version: string; platform: string }>('desktop_get_info'),
  getSettings: () => invoke<DesktopSettings>('desktop_get_settings'),
  updateSettings: (settings: Partial<DesktopSettings>) => invoke('desktop_update_settings', { settings }),
  syncBots: (bots: WidgetBot[]) => invoke('desktop_sync_bots', { bots }),
  setWidgetExpression: (expression: Expression) => invoke('desktop_set_widget_expression', { expression }),
  setWidgetCaptureMode: (mode: CaptureMode) => invoke('desktop_set_widget_capture_mode', { mode }),
  openDevtools: () => invoke('desktop_open_devtools'),
  checkUpdate: () => invoke<string | null>('desktop_check_update'),
  beginPointPick: (request: PickRequest) => invoke('begin_point_pick', { request }),
  cancelPointPick: (requestId?: string) => invoke('cancel_point_pick', requestId ? { requestId } : undefined),
};

export function releaseVoicePicker() {
  if (isDesktop()) void desktop.setWidgetCaptureMode('None').catch(() => {});
}

export async function listen<K extends keyof Events>(name: K, signal: AbortSignal, receive: (payload: Events[K]) => void) {
  const events = shell()?.event;
  if (!events?.listen) throw new Error('Desktop events unavailable');
  const off = await events.listen<Events[K]>(name, ({ payload }) => { if (!signal.aborted) receive(payload); });
  if (signal.aborted) off();
  else signal.addEventListener('abort', off, { once: true });
}

function clean(value: unknown, limit: number) {
  if (typeof value !== 'string') return undefined;
  const text = value.replace(/(?:\w+:\/\/|[a-z]:\\|\\\\|(?:^|\s)\/|~\/|www\.)\S+/gi, '')
    .replace(/(?:password|secret|token|api[_ -]?key|authorization)\s*[:=].*|bearer\s+\S+/gi, '')
    .replace(/[\p{Cc}\p{Cf}]/gu, ' ').trim();
  return [...text].slice(0, limit).join('') || undefined;
}

export const selectionKey = (selection: PointSelection) => selection.selectionId ?? selection.requestId ?? undefined;

function selectionMode(mode: unknown): PointContext['selection_mode'] {
  switch (mode) {
    case 'snap': case 'control': case 'visual': case 'window': return 'snap';
    default: return 'rectangle';
  }
}

export function pointFile(selection: PointSelection) {
  const raw: Record<string, unknown> = selection.context ?? selection.pointContext ?? selection;
  const context: PointContext = {
    selection_mode: selectionMode(raw.selection_mode ?? raw.selectionMode),
    app_name: clean(raw.app_name ?? raw.appName, 128) || 'Desktop',
    window_title: clean(raw.window_title ?? raw.windowTitle, 256),
    control_type: clean(raw.control_type ?? raw.controlType, 64),
    control_name: clean(raw.control_name ?? raw.controlName, 128),
    accessible_text: clean(raw.accessible_text ?? raw.accessibleText, 4096),
  };
  const image = selection.imageBytes ?? selection.pngBytes ?? selection.imageBase64 ?? selection.pngBase64;
  if (!image?.length) throw new Error('Invalid selection');
  const bytes = typeof image === 'string' ? Uint8Array.from(atob(image.replace(/^data:image\/png;base64,/, '')), c => c.charCodeAt(0)) : new Uint8Array(image);
  const file = new File([bytes], `point-and-chat-${Date.now()}.png`, { type: 'image/png' });
  return { file, context, selectionId: selectionKey(selection) };
}

export async function pickPoint(request: PickRequest, signal: AbortSignal) {
  const listeners = new AbortController();
  const { requestId } = request;
  let started = false;
  try {
    const selection = await new Promise<PointSelection>((resolve, reject) => {
      const cancel = () => reject(new DOMException('Cancelled', 'AbortError'));
      signal.addEventListener('abort', () => {
        if (started && !listeners.signal.aborted) void desktop.cancelPointPick(requestId).catch(() => {});
        cancel();
      }, { once: true });
      void Promise.all([
        listen('point://completed', listeners.signal, s => { if (s.requestId === requestId) resolve(s); }),
        listen('point://cancelled', listeners.signal, s => { if (s.requestId === requestId) cancel(); }),
        listen('point://failed', listeners.signal, s => { if (s.requestId === requestId) reject(new Error('Selection failed')); }),
      ]).then(() => {
        signal.throwIfAborted();
        started = true;
        return desktop.beginPointPick(request);
      }).catch(reject);
    });
    return pointFile(selection);
  } finally { listeners.abort(); }
}

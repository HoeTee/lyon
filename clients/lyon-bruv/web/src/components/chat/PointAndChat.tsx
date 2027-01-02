import { useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Crosshair } from 'lucide-react';
import { api } from '../../api/client';
import { useArtifactPreview } from '../common/ArtifactAccess';
import { useAppStore, type ChatArtifactRef } from '../../state/store';

export function CaptureBadge({ file, threadId }: { file: ChatArtifactRef; threadId?: string }) {
  const url = api.artifactInlineUrl(file.artifactId);
  const preview = useArtifactPreview(url);
  return <button type="button" title={file.filename} className="shrink-0 overflow-hidden rounded-lg ring-1 ring-cyan-300/60"
    style={{ width: 28, height: 28, minWidth: 28, minHeight: 28 }} onContextMenu={e => e.preventDefault()}
    onClick={() => useAppStore.getState().setFullscreenFile({ path: file.filename, content: '', previewUrl: url,
      attachment: threadId ? { threadId, file } : undefined, downloadUrl: api.artifactDownloadUrl(file.artifactId) })}>
    <img width={28} height={28} className="size-full object-cover" src={preview} alt={file.filename} />
  </button>;
}

// Leave room for base64 and the JSON envelope under the realtime relay's 2 MiB frame limit.
export async function voicePreview(file: File): Promise<string | undefined> {
  if (file.size > 1400 * 1024) {
    const image = await createImageBitmap(file);
    try {
      const canvas = document.createElement('canvas');
      const scale = Math.min(1, 1200 / Math.max(image.width, image.height));
      canvas.width = Math.max(1, Math.round(image.width * scale));
      canvas.height = Math.max(1, Math.round(image.height * scale));
      canvas.getContext('2d')!.drawImage(image, 0, 0, canvas.width, canvas.height);
      const url = canvas.toDataURL('image/jpeg', 0.8);
      return url.length < 2000000 ? url : undefined;
    } finally { image.close(); }
  }
  return new Promise(resolve => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result));
    reader.onerror = () => resolve(undefined);
    reader.readAsDataURL(file);
  });
}

export async function freezeScreen(signal: AbortSignal) {
  const stream = await navigator.mediaDevices.getDisplayMedia({ video: true, audio: false });
  const tracks = stream.getTracks();
  const video = document.createElement('video');
  const cleanup = new AbortController();
  try {
    signal.throwIfAborted();
    video.muted = true;
    video.playsInline = true;
    video.srcObject = stream;
    await new Promise<void>((resolve, reject) => {
      const cancel = () => reject(new DOMException('Cancelled', 'AbortError'));
      const options = { signal: cleanup.signal };
      signal.addEventListener('abort', cancel, options);
      for (const track of tracks) {
        if (track.readyState === 'ended') return cancel();
        track.addEventListener('ended', cancel, options);
      }
      const timer = setTimeout(cancel, 10000);
      cleanup.signal.addEventListener('abort', () => clearTimeout(timer));
      video.addEventListener('error', () => reject(new Error('video error')), { ...options, once: true });
      video.play().then(resolve, reject);
    });
    signal.throwIfAborted();
    const frame = document.createElement('canvas');
    frame.width = video.videoWidth;
    frame.height = video.videoHeight;
    if (!frame.width || !frame.height) throw new Error();
    frame.getContext('2d')!.drawImage(video, 0, 0);
    return frame;
  } finally {
    cleanup.abort();
    tracks.forEach(track => track.stop());
    video.srcObject = null;
  }
}

type Point = { x: number; y: number };
type Region = Point & { width: number; height: number; snap?: boolean };
const clamp = (n: number, max: number) => Math.max(0, Math.min(n, max));

export async function captureFile(frame: HTMLCanvasElement, { x, y, width, height }: Region) {
  const canvas = document.createElement('canvas');
  for (let scale = Math.min(1, 1920 / Math.max(width, height)); ; scale *= 0.8) {
    canvas.width = Math.max(1, Math.round(width * scale));
    canvas.height = Math.max(1, Math.round(height * scale));
    canvas.getContext('2d')!.drawImage(frame, x, y, width, height, 0, 0, canvas.width, canvas.height);
    const png = await new Promise<Blob | null>(resolve => canvas.toBlob(resolve, 'image/png'));
    if (!png) throw new Error();
    if (png.size <= 3.5 * 1024 * 1024) return new File([png], `point-and-chat-${Date.now()}.png`, { type: 'image/png' });
    if (canvas.width === 1 && canvas.height === 1) throw new Error();
  }
}

export function CropOverlay({ frame, zh, cancel, confirm }: {
  frame: HTMLCanvasElement; zh: boolean; cancel: () => void; confirm: (region: Region) => void;
}) {
  const [start, setStart] = useState<Point>();
  const [cursor, setCursor] = useState<Point>({ x: innerWidth / 2, y: innerHeight / 2 });
  const container = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    frame.className = 'block max-h-screen max-w-[100vw]';
    container.current!.appendChild(frame);
    return () => frame.remove();
  }, [frame]);
  function point(p: Point) {
    const r = frame.getBoundingClientRect();
    return { x: clamp(Math.round((p.x - r.left) * frame.width / r.width), frame.width),
      y: clamp(Math.round((p.y - r.top) * frame.height / r.height), frame.height) };
  }
  const region = (a: Point, b: Point) => ({ left: Math.min(a.x, b.x), top: Math.min(a.y, b.y),
    width: Math.abs(a.x - b.x), height: Math.abs(a.y - b.y) });
  return createPortal(<div role="dialog" aria-modal="true" aria-label={zh ? '指向并对话' : 'Point and Chat'} data-popover
    className="fixed inset-0 z-[1000] grid place-items-center overflow-hidden bg-black select-none" onContextMenu={e => e.preventDefault()}>
    <div ref={container} data-freeze-frame className="touch-none cursor-none" onPointerCancel={cancel}
      onPointerDown={e => {
        if (e.button !== 0 || start) return;
        e.currentTarget.setPointerCapture(e.pointerId);
        const p = { x: e.clientX, y: e.clientY };
        setStart(p); setCursor(p);
      }}
      onPointerMove={e => setCursor({ x: e.clientX, y: e.clientY })}
      onPointerUp={e => {
        if (!start || !e.currentTarget.hasPointerCapture(e.pointerId)) return;
        const end = { x: e.clientX, y: e.clientY };
        const a = point(start), b = point(end);
        const rect = region(a, b);
        if (rect.width && rect.height && Math.hypot(start.x - end.x, start.y - end.y) >= 4) {
          confirm({ x: rect.left, y: rect.top, width: rect.width, height: rect.height });
        } else {
          const width = Math.min(640, frame.width), height = Math.min(420, frame.height);
          confirm({ x: clamp(b.x - width / 2, frame.width - width), y: clamp(b.y - height / 2, frame.height - height), width, height, snap: true });
        }
      }} />
    {start && <div className="pointer-events-none fixed border-2 border-cyan-300 shadow-[0_0_16px_#22d3ee,0_0_0_9999px_#0005]" style={region(start, cursor)} />}
    <Crosshair className="pointer-events-none fixed text-cyan-300 drop-shadow-md" style={{ left: cursor.x - 12, top: cursor.y - 12 }} />
    <div className="pointer-events-none fixed rounded-full border border-cyan-200/60 bg-teal-900/80 px-4 py-2 text-sm text-cyan-100 shadow-lg backdrop-blur"
      style={{ left: `min(${cursor.x + 18}px, max(4px, 100vw - 260px))`, top: Math.min(cursor.y + 18, innerHeight - 50) }}>
      {zh ? '点击或框选添加 · 按 Esc 取消' : 'Click to add · Esc to cancel'}
    </div>
    <button autoFocus className="fixed top-4 right-4 rounded-full bg-black/75 px-4 py-2 text-white" onClick={cancel}>{zh ? '取消' : 'Cancel'}</button>
  </div>, document.body);
}

import { useEffect, useState } from 'react';
import { api } from '../../api/client';

export function useThumbnail(wid: string | undefined, bot: string) {
  const [preview, setPreview] = useState<string>();
  useEffect(() => {
    setPreview(undefined);
    if (!wid) return;
    let run: AbortController | undefined;
    let url: string | undefined;
    let timer: number;
    async function refresh(id: string, signal: AbortSignal) {
      try {
        const blob = await api.desktopThumbnail(id, bot, signal);
        if (signal.aborted) return;
        if (url) URL.revokeObjectURL(url);
        url = blob ? URL.createObjectURL(blob) : undefined;
        setPreview(url);
      } catch { /* Keep the avatar or last frame on transient read failures. */ }
      if (!signal.aborted) timer = window.setTimeout(() => void refresh(id, signal), 10000);
    }
    function pause() {
      window.clearTimeout(timer);
      run?.abort();
      run = undefined;
    }
    const syncVisibility = () => {
      if (document.hidden) return pause();
      if (run) return;
      run = new AbortController();
      void refresh(wid, run.signal);
    };
    document.addEventListener('visibilitychange', syncVisibility);
    syncVisibility();
    return () => {
      document.removeEventListener('visibilitychange', syncVisibility);
      pause();
      if (url) URL.revokeObjectURL(url);
    };
  }, [wid, bot]);
  return wid ? preview : undefined;
}

import { useEffect, useState, type ComponentProps } from 'react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import { getMessages } from '../../i18n';
import { useAppStore } from '../../state/store';

async function artifactBlob(url: string, signal?: AbortSignal) {
  const endpoint = new URL(url, location.href);
  const base = new URL(api.buildUrl('/v1/artifacts/'), location.href);
  if (endpoint.origin !== base.origin || !endpoint.pathname.startsWith(base.pathname)) throw new Error();
  const response = await fetch(endpoint, { signal, credentials: 'include', headers: api.buildAuthHeaders() });
  if (!response.ok) throw new Error();
  return response.blob();
}

export function ArtifactDownload({ href, filename, ...props }: ComponentProps<'a'> & { href: string; filename: string }) {
  const t = getMessages(useAppStore(s => s.locale));
  return <a {...props} href={href} download={filename} onClick={async event => {
    if (!api.getBearerToken()) return;
    event.preventDefault();
    try {
      const blob = await artifactBlob(href);
      const link = document.createElement('a');
      link.download = filename;
      link.href = URL.createObjectURL(blob);
      try { link.click(); } finally { setTimeout(() => URL.revokeObjectURL(link.href), 1000); }
    } catch { toast.error(t.common.unknownError); }
  }} />;
}

export function useArtifactPreview(url?: string) {
  const [preview, setPreview] = useState<{ source: string; blob: string }>();
  const t = getMessages(useAppStore(s => s.locale));
  const bearer = !!api.getBearerToken();
  useEffect(() => {
    if (!url || !bearer) return;
    const controller = new AbortController();
    let blob: string | undefined;
    void artifactBlob(url, controller.signal).then(data => {
      if (controller.signal.aborted) return;
      blob = URL.createObjectURL(data);
      setPreview({ source: url, blob });
    }).catch(() => { if (!controller.signal.aborted) toast.error(t.common.unknownError); });
    return () => { controller.abort(); if (blob) URL.revokeObjectURL(blob); setPreview(undefined); };
  }, [url, bearer, t.common.unknownError]);
  return bearer ? (preview?.source === url ? preview?.blob : undefined) : url;
}

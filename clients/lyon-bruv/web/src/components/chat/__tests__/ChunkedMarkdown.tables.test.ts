// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { expect, it, vi } from 'vitest';
import { ChunkedMarkdown } from '../ChunkedMarkdown';

const header = '| Name | Source |';
const table = `${header}\n| :--- | ---: |\n| **A** | [docs](https://example.org) |\n| B | [unsafe](javascript:alert(1)) |`;

it('holds split delimiters, then renders and copies just the sanitized table in draft and final replies', async () => {
  const host = document.createElement('div');
  const root = createRoot(host);
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('navigator', { clipboard: { writeText } });
  try {
    for (const partial of ['| Na', header, `${header}\n| :--`, `${header}\n| :--- | :`, 'Name | Source\n---|']) {
      act(() => root.render(createElement(ChunkedMarkdown, { content: `Intro\n\n${partial}`, streaming: true })));
      expect(host.textContent?.trim()).toBe('Intro');
    }
    for (const streaming of [true, false]) {
      act(() => root.render(createElement(ChunkedMarkdown, { content: `Intro\n\n${table}\n\nSaved: \`/workspace/file.md\``, streaming })));
      expect(host.querySelectorAll('table')).toHaveLength(1);
      expect(host.querySelector('td strong')?.textContent).toBe('A');
      expect(host.querySelectorAll('a[href]')).toHaveLength(1);
      expect(host.querySelector('td a')?.getAttribute('href')).toBe('https://example.org');
      expect(host.querySelector('code')?.textContent).toBe('/workspace/file.md');
      await act(async () => host.querySelector('button')!.click());
      expect(writeText).toHaveBeenLastCalledWith(table);
    }
    expect(writeText).toHaveBeenCalledTimes(2);
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});

it.each([true, false])('keeps table syntax literal in fences and renders unbordered tables (streaming=%s)', streaming => {
  const host = document.createElement('div');
  const root = createRoot(host);
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  try {
    act(() => root.render(createElement(ChunkedMarkdown, { streaming, content: `~~~md\n${table}\n~~~\nA | B\n---|---\n1 | 2` })));
    expect(host.querySelector('pre')?.textContent).toBe(table);
    expect(host.querySelectorAll('table')).toHaveLength(1);
    expect(host.querySelector('td')?.textContent).toBe('1');
    expect(host.querySelectorAll('button')).toHaveLength(2);
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});

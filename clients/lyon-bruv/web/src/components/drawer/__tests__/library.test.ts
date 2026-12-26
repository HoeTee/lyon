import { expect, it } from 'vitest';
import { artifactType, groupArtifacts } from '../Library';

it.each([
  ['demo.MP4', 'text/plain', 'video'], ['photo', 'image/png', 'image'],
  ['audio.wav', '', 'audio'], ['archive.zip', 'application/octet-stream', 'binary'],
  ['guide.md', '', 'text'], ['main.tsx', '', 'text'],
])('classifies %s before selecting a preview', (filename, mimeType, expected) => {
  expect(artifactType({ artifactId: 'a', filename, mimeType })).toBe(expected);
});

it('splits the local week at Monday midnight and always places unknown times last', () => {
  const now = new Date(2026, 11, 27, 12);
  const rows = ['2026-12-20T23:59:59', '2026-12-21T00:00:00', '0001-01-01T00:00:00Z'].map((createdAt, seq) => ({
    seq, createdAt, artifactId: String(seq), filename: 'same.md',
  }));
  expect([...groupArtifacts(rows, false, now).keys()]).toEqual(['week', 'earlier', 'undated']);
  expect([...groupArtifacts(rows, true, now).keys()]).toEqual(['earlier', 'week', 'undated']);
});

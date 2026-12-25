import { describe, expect, it } from 'vitest';
import { stripEnvelopeHeader } from '../messageText';

describe('REQ-UI-002 envelope removal', () => {
  it.each(['human:usr_3e277b72-0ce · submit · HUMAN_ORIGIN', 'bot:helper', 'system:notice'])('strips %s', (header) => {
    expect(stripEnvelopeHeader(`  [From ${header}] \r\n你好\n[TODO]`)).toBe('你好\n[TODO]');
  });
  it.each(['[TODO] fix bug', '[From human:a] inline', 'quote\n[From bot:x]\nhello', '  code'])('preserves %j', (text) => {
    expect(stripEnvelopeHeader(text)).toBe(text);
  });
});

export function stripEnvelopeHeader(raw: string): string {
  return raw.replace(/^\s*\[From (?:human|bot|system):[^\]\r\n]*\][ \t]*\r?\n/, '');
}

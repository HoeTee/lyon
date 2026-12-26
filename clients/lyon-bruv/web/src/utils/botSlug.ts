export function buildBotSlug(rawName: string): string {
  const name = rawName.trim();
  const slug = name.replace(/[^A-Za-z0-9._]+/g, '-').replace(/^-|-$/g, '').toLowerCase();
  if (/[a-z]/.test(slug) || (/\d/.test(slug) && !/[^\x00-\x7f]/.test(name))) return slug;

  let hash = 0;
  for (const char of name) hash = (hash * 31 + char.codePointAt(0)!) >>> 0;
  return `bot-${(hash & 0xffffff).toString(16).padStart(6, '0')}`;
}

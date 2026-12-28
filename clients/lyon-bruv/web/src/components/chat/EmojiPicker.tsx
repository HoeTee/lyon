import { Search } from 'lucide-react';
import { useState } from 'react';
import data from 'emoji-picker-element-data/en/emojibase/data.json';

// Gateway validEmoji: Unicode 17 bases, optional presentation/tone and ZWJ joins.
const base = '[©®‼⁉™ℹ↔-↙↩-↪⌚-⌛⌨⏏⏩-⏳⏸-⏺Ⓜ▪-▫▶◀◻-◾☀-☄☎☑☔-☕☘☝' +
  '☠☢-☣☦☪☮-☯☸-☺♀♂♈-♓♟-♠♣♥-♦♨♻♾-♿⚒-⚗⚙⚛-⚜⚠-⚡⚧⚪-⚫⚰-⚱⚽-⚾⛄-⛅' +
  '⛈⛎-⛏⛑⛓-⛔⛩-⛪⛰-⛵⛷-⛺⛽✂✅✈-✍✏✒✔✖✝✡✨✳-✴❄❇❌❎❓-❕' +
  '❗❣-❤➕-➗➡➰➿⤴-⤵⬅-⬇⬛-⬜⭐⭕〰〽㊗㊙🀄🃏🅰-🅱🅾-🅿🆎🆑-🆚🈁-🈂🈚🈯' +
  '🈲-🈺🉐-🉑🌀-🌡🌤-🎓🎖-🎗🎙-🎛🎞-🏰🏳-🏵🏷-🏺🐀-📽📿-🔽🕉-🕎🕐-🕧🕯-🕰🕳-🕺🖇🖊-🖍🖐🖕-🖖🖤-🖥🖨🖱-🖲🖼🗂-🗄' +
  '🗑-🗓🗜-🗞🗡🗣🗨🗯🗳🗺-🙏🚀-🛅🛋-🛒🛕-🛘🛜-🛥🛩🛫-🛬🛰🛳-🛼🟠-🟫🟰🤌-🤺🤼-🥅🥇-🧿🩰-🩼🪀-🪊🪎-🫆' +
  '🫈🫍-🫜🫟-🫪🫯-🫸]\uFE0F?[🏻-🏿]?';
const sequence = new RegExp(`^(?:[#*0-9]\uFE0F?\u20E3|[🇦-🇿]{2}|${base}(?:\u200D${base})*)$`, 'u');
const encoder = new TextEncoder();
const reactions = data.filter(({ emoji }) => encoder.encode(emoji).length <= 32 && sequence.test(emoji));

const names = ['Smileys & emotion', 'People & body', 'Components', 'Animals & nature', 'Food & drink',
  'Travel & places', 'Activities', 'Objects', 'Symbols', 'Flags'];
// Keep the initial seven rows in Unicode 16 order, then offer newer glyphs.
const groups = names.map((name, i) => ({ name, items: reactions.filter(e => e.group === i)
  .sort((a, b) => Number(a.version > 16) - Number(b.version > 16))
  .map(e => ({ ...e, keywords: [e.emoji, e.annotation, ...e.tags ?? [], ...e.shortcodes ?? []].join(' ').toLowerCase() })) }));

export default function EmojiPicker({ choose }: { choose: (emoji: string) => void }) {
  const [query, setQuery] = useState('');
  const search = query.trim().toLowerCase();
  return <div className="w-[264px] max-w-full bg-[#202020] text-white">
    <label className="flex items-center gap-2 border-b border-white/10 px-3 py-2 text-white/65">
      <Search size={15} /><input autoFocus type="search" placeholder="Search emoji" aria-label="Search emoji"
        className="min-w-0 flex-1 bg-transparent outline-none" value={query} onChange={e => setQuery(e.target.value)} />
    </label>
    <div key={search} className="h-[240px] overflow-y-auto overscroll-contain px-2 [scrollbar-width:thin]">
      {groups.map(({ name, items }) => {
        const matches = search ? items.filter(e => e.keywords.includes(search)) : items;
        return matches.length ? <section key={name}>
          <h3 className="flex h-[30px] items-center px-1 text-xs text-white/65">{name}</h3>
          <div className="grid grid-cols-8 auto-rows-[30px] text-lg">
            {matches.map(e => <button key={e.emoji} title={e.annotation} onClick={() => choose(e.emoji)}
              className="rounded-lg hover:bg-white/10 focus-visible:bg-white/10">{e.emoji}</button>)}
          </div>
        </section> : null;
      })}
    </div>
  </div>;
}

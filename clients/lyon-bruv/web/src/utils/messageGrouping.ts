import type { ChatMessage } from '../state/store';

export function messageGrouping(messages: readonly Pick<ChatMessage, 'role' | 'createdAt'>[], divider = -1) {
  const breaks = messages.map(({ createdAt }, index) => {
    const previous = messages[index - 1]?.createdAt;
    if (!createdAt || !previous) return false;
    const now = new Date(createdAt), before = new Date(previous);
    return Number.isFinite(+now) && Number.isFinite(+before) &&
      (+now - +before >= 30 * 60_000 || now.toDateString() !== before.toDateString());
  });
  return messages.map(({ role }, index) => {
    const isFirstInGroup = breaks[index] || index === divider || messages[index - 1]?.role !== role;
    const isLastInGroup = breaks[index + 1] || index + 1 === divider || messages[index + 1]?.role !== role;
    const top = isFirstInGroup ? 18 : 6;
    const bottom = isLastInGroup ? 18 : 6;
    return {
      dateBreak: breaks[index],
      isFirstInGroup,
      isLastInGroup,
      gapClass: isFirstInGroup ? 'mt-[14px]' : 'mt-[3px]',
      corners:
        role === 'user'
          ? { borderTopRightRadius: top, borderBottomRightRadius: bottom }
          : { borderTopLeftRadius: top, borderBottomLeftRadius: bottom },
    };
  });
}

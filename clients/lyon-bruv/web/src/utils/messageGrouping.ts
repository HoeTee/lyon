import type { ChatMessage } from '../state/store';

export function messageGrouping(messages: readonly Pick<ChatMessage, 'role'>[], divider = -1) {
  return messages.map(({ role }, index) => {
    const isFirstInGroup = index === divider || messages[index - 1]?.role !== role;
    const isLastInGroup = index + 1 === divider || messages[index + 1]?.role !== role;
    const top = isFirstInGroup ? 18 : 6;
    const bottom = isLastInGroup ? 18 : 6;
    return {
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

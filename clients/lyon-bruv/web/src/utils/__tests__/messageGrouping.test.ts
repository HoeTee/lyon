import { describe, expect, it } from 'vitest';
import { messageGrouping } from '../messageGrouping';

const user = { role: 'user' } as const;
const agent = { role: 'assistant' } as const;

describe('messageGrouping', () => {
  it('handles empty history', () => expect(messageGrouping([])).toEqual([]));

  it('leaves a single bubble round', () => {
    expect(messageGrouping([agent])[0]).toMatchObject({
      isFirstInGroup: true,
      isLastInGroup: true,
      corners: { borderTopLeftRadius: 18, borderBottomLeftRadius: 18 },
    });
  });

  it('joins only the left edge of assistant replies', () => {
    const group = messageGrouping([agent, agent, agent]);
    expect(group.map((g) => g.corners)).toEqual([
      { borderTopLeftRadius: 18, borderBottomLeftRadius: 6 },
      { borderTopLeftRadius: 6, borderBottomLeftRadius: 6 },
      { borderTopLeftRadius: 6, borderBottomLeftRadius: 18 },
    ]);
    expect(group.slice(1).map((g) => g.gapClass)).toEqual(['mt-[3px]', 'mt-[3px]']);
  });

  it('joins only the right edge of user messages', () => {
    const group = messageGrouping([user, user]);
    expect(group[0]?.corners).toEqual({ borderTopRightRadius: 18, borderBottomRightRadius: 6 });
    expect(group[1]?.corners).toEqual({ borderTopRightRadius: 6, borderBottomRightRadius: 18 });
    expect(group[1]?.gapClass).toBe('mt-[3px]');
  });

  it('separates alternating speakers by 14px', () => {
    for (const item of messageGrouping([agent, user, agent])) {
      expect(item).toMatchObject({ isFirstInGroup: true, isLastInGroup: true, gapClass: 'mt-[14px]' });
    }
  });

  it('breaks a group at the unread divider', () => {
    const group = messageGrouping([agent, agent], 1);
    expect(group[0]?.isLastInGroup).toBe(true);
    expect(group[1]?.isFirstInGroup).toBe(true);
  });
});

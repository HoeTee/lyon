// @vitest-environment jsdom
import * as fc from 'fast-check';
import { expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import { voiceTimeline } from '../../components/chat/voiceTimeline';
import { wire } from './voiceWire';

it('dispatches once per turn ID with the latest unsent policy and hides voice echoes', async () => {
  const events = fc.array(fc.constantFrom('finish', 'steer', 'duplicate', 'busy', 'idle', 'echo'), { minLength: 2, maxLength: 24 });
  await fc.assert(fc.asyncProperty(events, async sequence => {
    const w = await wire();
    const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 1 });
    const controls = vi.spyOn(api, 'controlTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'RUNNING', revision: 1, serial: 1, kind: 'STEER' });
    const settle = async () => { for (let i = 0; i < 6; i++) await Promise.resolve(); };
    try {
      w.tool('run_bot_task', { instruction: 'lookup' }, 'start');
      await settle();
      let generation = 0;
      let count = 0;
      for (const event of [...sequence, 'busy', 'finish', 'steer', 'idle', 'idle']) {
        if (event === 'busy') w.frame('response.created');
        if (event === 'idle') w.frame('response.done');
        if (event === 'finish') w.finish('one\ntwo\nthree');
        if (event === 'steer') w.tool('steer_bot_task', { instruction: ' ', speech_constraint: `top 1, policy #${++generation}.` });
        if (event === 'duplicate') w.tool('run_bot_task', { instruction: 'lookup' }, 'start');
        if (event === 'echo' || event === 'idle') {
          const ids = [submit.mock.calls[0][1].requestId, ...controls.mock.calls.map(([, , body]) => body.requestId), 'typed'];
          const messages = ids.map((request_id, seq) => ({ request_id, role: 'user' as const, id: `${seq}`, seq: seq + 1, turnId: 'job', content: 'same' }));
          expect(voiceTimeline({ ...w.thread(), messages }).rows).toEqual([messages.at(-1)]);
        }
        await settle();
        for (const announcement of w.announcements().slice(count)) {
          expect(count).toBe(0);
          if (generation) expect(announcement).toContain(`top 1, policy #${generation}.`);
          count++;
        }
      }
      expect(w.announcements()).toHaveLength(1);
      expect(submit).toHaveBeenCalledOnce();
    } finally {
      await w.close();
      vi.restoreAllMocks();
      vi.unstubAllGlobals();
    }
  }), { numRuns: 550, seed: 1401 });
}, 20000);

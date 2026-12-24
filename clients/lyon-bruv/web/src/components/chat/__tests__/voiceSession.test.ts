import { describe, expect, it } from 'vitest';
import { APIError } from '../../../api/client';
import { getMessages } from '../../../i18n';
import { useAppStore } from '../../../state/store';
import { finalReply, transition, voiceError, type VoiceState } from '../VoiceSession';

const idle: VoiceState = { phase: 'idle' };
const phases = ['idle', 'listening', 'transcribing', 'thinking', 'speaking'] as const;
const actions = ['start', 'recorded', 'transcribed', 'ready', 'ended'] as const;

describe('voice session', () => {
  it('records, submits, waits for a reply and returns to idle after playback', () => {
    let state = idle;
    const seen = actions.map((event) => (state = transition(state, event)).phase);
    expect(seen).toEqual(['listening', 'transcribing', 'thinking', 'speaking', 'idle']);
  });

  it.each(phases)('cancels, recovers and ignores out-of-order callbacks in %s', (phase) => {
    const state = { phase };
    expect(transition(state, 'cancel')).toEqual(idle);
    expect(transition(state, 'failed')).toEqual({ ...idle, error: 'failed' });
    for (const action of actions) {
      if (action !== actions[phases.indexOf(phase)]) expect(transition(state, action)).toBe(state);
    }
  });

  it('allows retry after microphone access is denied', () => {
    const error = voiceError(new DOMException('Blocked', 'NotAllowedError'), 'capture');
    const denied = transition({ phase: 'listening' }, error);
    expect(voiceError(new DOMException('Blocked', 'NotAllowedError'), 'playback')).toBe('failed');
    expect(denied).toEqual({ ...idle, error: 'denied' });
    expect(transition(denied, 'start')).toEqual({ phase: 'listening' });
  });

  it.each(['transcribing', 'thinking'] as const)(
    'points to provider settings for audio 503 during %s',
    (phase) => {
      const unavailable = new APIError(503, { code: 'UNAVAILABLE' });
      const state = transition({ phase }, voiceError(unavailable, 'audio'));
      expect(state).toEqual({ ...idle, error: 'unavailable' });
      for (const locale of ['zh-CN', 'en-US'] as const) {
        const t = getMessages(locale);
        expect(t.voiceSession.unavailable).toContain(t.settings.tabModels);
      }
      expect(transition(state, 'start')).toEqual({ phase: 'listening' });
      expect(voiceError(unavailable, 'submit')).toBe('failed');
      expect(voiceError(new APIError(400, {}), 'audio')).toBe('failed');
    },
  );

  it('only speaks the submitted turn after its successful terminal frame', () => {
    const tid = 'voice-test';
    let seq = 0;
    const emit = (turn_id: string, kind: string, text = '') =>
      useAppStore.getState().applyPlane2Durable({
        thread_id: tid,
        seq: ++seq,
        kind,
        turn_id,
        payload: { text },
      });
    const reply = () => finalReply(useAppStore.getState().threads[tid], 'mine');
    emit('other', 'assistant.message', 'unrelated');
    emit('other', 'turn.completed');
    emit('mine', 'assistant.message', 'intermediate tool progress');
    emit('mine', 'assistant.message', 'hello');
    expect(reply()).toBeUndefined();
    emit('mine', 'turn.succeeded');
    expect(reply()).toBe('hello');
    emit('done', 'turn.completed', 'terminal reply');
    expect(finalReply(useAppStore.getState().threads[tid], 'done')).toBe('terminal reply');
    emit('next', 'turn.cancelled');
    expect(finalReply(useAppStore.getState().threads[tid], 'next')).toBeNull();
  });
});

import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';
import { expect, it } from 'vitest';

function worklet() {
  const messages: Float32Array[] = [];
  const generations: number[] = [];
  type Processor = {
    process(inputs: Float32Array[][]): boolean;
    port: { onmessage(event: { data: { type: 'reset'; generation: number } }): void };
  };
  let processor!: Processor;
  runInNewContext(readFileSync('public/voice-pcm.js', 'utf8'), {
    AudioWorkletProcessor: class {
      port = { postMessage({ pcm, generation }: { pcm: Float32Array; generation: number }) {
        messages.push(structuredClone(pcm));
        generations.push(generation);
      } };
    },
    registerProcessor(name: string, ctor: new () => Processor) {
      expect(name).toBe('voice-pcm');
      processor = new ctor();
    },
  });
  return { processor, messages, generations };
}

it('discards partial batches at mute and unmute boundaries', () => {
  const { processor, messages, generations } = worklet();
  processor.process([[new Float32Array(1024).fill(1)]]);
  processor.port.onmessage({ data: { type: 'reset', generation: 1 } });
  processor.process([[new Float32Array(1024)]]);
  expect(messages).toHaveLength(0);
  processor.port.onmessage({ data: { type: 'reset', generation: 2 } });
  processor.process([[new Float32Array(2048).fill(.25)]]);
  expect(generations).toEqual([2]);
  expect(messages[0].every(sample => sample === .25)).toBe(true);
});

it('posts 100 complete batches for 1600 render quanta', () => {
  const { processor, messages } = worklet();
  const inputs = [[new Float32Array(128)]];
  for (let i = 0; i < 1600; i++) processor.process(inputs);
  expect(messages).toHaveLength(100);
  expect(messages.every(pcm => pcm.length === 2048)).toBe(true);
});

it('keeps mono samples in order across gaps, oversized blocks and partial tails', () => {
  const { processor, messages } = worklet();
  const samples = Float32Array.from({ length: 6144 }, (_, i) => i / 8192);
  processor.process([[samples.subarray(0, 37), new Float32Array(37)]]);
  expect(processor.process([])).toBe(true);
  processor.process([[samples.subarray(37, 6143)]]);
  expect(messages.map(m => m.length)).toEqual([2048, 2048]);
  processor.process([[samples.subarray(6143)]]);
  expect(messages.flatMap(m => Array.from(m))).toEqual(Array.from(samples));
});

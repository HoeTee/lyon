import { readFileSync } from 'node:fs';
import { runInNewContext } from 'node:vm';
import { expect, it } from 'vitest';

function worklet() {
  const messages: Float32Array[] = [];
  type Processor = { process(inputs: Float32Array[][]): boolean };
  let processor!: Processor;
  runInNewContext(readFileSync('public/voice-pcm.js', 'utf8'), {
    AudioWorkletProcessor: class {
      port = { postMessage: (pcm: Float32Array) => messages.push(structuredClone(pcm)) };
    },
    registerProcessor(name: string, ctor: new () => Processor) {
      expect(name).toBe('voice-pcm');
      processor = new ctor();
    },
  });
  return { processor, messages };
}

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

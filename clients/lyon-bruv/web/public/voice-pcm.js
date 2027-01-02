class VoicePCM extends AudioWorkletProcessor {
  batch = new Float32Array(2048);
  used = 0;

  process(inputs) {
    const mono = inputs[0]?.[0];
    if (!mono) return true;
    for (let offset = 0; offset < mono.length;) {
      const count = Math.min(this.batch.length - this.used, mono.length - offset);
      this.batch.set(count === mono.length ? mono : mono.subarray(offset, offset + count), this.used);
      offset += count;
      this.used += count;
      if (this.used === this.batch.length) {
        this.port.postMessage(this.batch);
        this.used = 0;
      }
    }
    return true;
  }
}
registerProcessor('voice-pcm', VoicePCM);

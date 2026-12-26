# Lyon local speech (RTX 4060 Ti)

On `100.99.32.117`, install Docker, a CUDA 12 compatible NVIDIA driver and the NVIDIA Container Toolkit. Restrict TCP 8091 to the gateway using the tailnet ACL. This private service has no bearer authentication.

1. In the gateway, set `LYON_SPEECH_MODELS_DIR` to persistent storage. Download and activate one STT model and `kokoro-zh` in Speech settings. Mount or sync **only the model files** into `/srv/lyon/speech-weights` on the GPU host, readable by UID 65532. Keep `providers/`, `preferences/` and `state.json` on the gateway.
2. SenseVoice and Kokoro use the catalog `.tar.bz2` files or their extracted directories. Allow 2 GiB of temporary disk for extraction. For GPU Whisper, place complete faster-whisper CTranslate2 exports (including `model.bin`, `config.json`, tokenizer and vocabulary) in `whisper-tiny/` or `whisper-large-v3-turbo/`. Without these directories the service loads the catalog `ggml-*.bin` with whisper.cpp on CPU. No model download occurs during inference.
3. From this directory run:

```sh
docker build --target cuda -t lyon-speech:cuda .
docker run -d --name lyon-speech --restart unless-stopped --gpus all \
  --cap-drop ALL -p 100.99.32.117:8091:8091 -e WHISPER_DEVICE=cuda \
  -v /srv/lyon/speech-weights:/models:ro lyon-speech:cuda
curl -fsS http://100.99.32.117:8091/health
```

For CPU use `--target cpu`, omit `--gpus all` and set `WHISPER_DEVICE=cpu`. Set `SHERPA_PROVIDER=cpu` to force CPU. The CUDA image uses the Linux x86-64 CUDA 12 Sherpa wheel. `auto` (default) and `cuda` attempt CUDA with CPU fallback. `/health` loads installed models, reports execution providers and generations, and can take time on cold start. Replace weights atomically; restart after changing auxiliary espeak data. **Pre-extract the archives on the host for production**: cold SenseVoice extraction can exceed the gateway's 60-second timeout. Preserve the top-level directories and warm both paths directly before enabling traffic:

```sh
curl -fsS http://100.99.32.117:8091/v1/audio/speech -H 'Content-Type: application/json' \
  -d '{"model":"kokoro-zh","input":"你好，今天天气真不错。","response_format":"wav"}' -o sample.wav
curl -fsS http://100.99.32.117:8091/v1/audio/transcriptions \
  -F model=sensevoice-small -F language=zh -F file=@sample.wav
```

Use the selected Whisper ID instead of `sensevoice-small` when applicable. Check `/v1/audio/voices` for the installed count and suggested speakers. Use decimal speaker IDs or upstream names (standard v1.1-zh bank ordering). An empty voice or `alloy` selects speaker 3, or 0 for English or smaller banks. Set **gateway** `LYON_LOCAL_SPEECH_URL=http://100.99.32.117:8091/v1`, restart the gateway and verify `local_endpoint_ready` in `/v1/speech/models`.

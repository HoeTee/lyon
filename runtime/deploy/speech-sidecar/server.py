"""Private, offline audio adapter. Run one worker per device."""

import ctypes
import hashlib
import io
import shutil
import os
import subprocess
import tarfile
import tempfile
import threading
import wave
from contextlib import contextmanager
from pathlib import Path

import numpy as np
from fastapi import FastAPI, Form, HTTPException, Request, Response, UploadFile
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field

app = FastAPI(docs_url=None, redoc_url=None, openapi_url=None)
ROOT = Path(os.getenv("LYON_SPEECH_MODELS_DIR", "/models"))
WHISPER = {
    "whisper-tiny": "ggml-tiny-q5_1.bin",
    "whisper-large-v3-turbo": "ggml-large-v3-turbo-q5_0.bin",
}
SENSE = "sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17"
KOKORO = "kokoro-multi-lang-v1_1"
scratch = tempfile.TemporaryDirectory(prefix="speech-")
lock = threading.Lock()


# Sherpa exports voices.bin in sorted filename order, not suffix order.
MALE = {9, 10, 11, 12, 13, 14, 15, 16, 20, 25, 29, 30, 31, 33, 34, 35,
        37, 41, 45, 50, 52, 53, 54, 55, 56, 57, 58, 61, 62, 63, 64, 65,
        66, 68, 69, 80, 81, 82, 89, 91, 95, 96, 97, 98, 100}
NAMES = ["af_maple", "af_sol", "bf_vale"] + sorted(
    f"z{'m' if n in MALE else 'f'}_{n:03}" for n in range(1, 101))
MODELS = {"sensevoice-small": SENSE, "kokoro-zh": KOKORO, **WHISPER}
loaded = {}


def failure(status, code, message):
    return HTTPException(status, {"code": code, "message": message})


@app.middleware("http")
async def bound_request(request: Request, call_next):
    if request.method == "POST":
        size = request.headers.get("content-length", "")
        if not size.isdecimal() or len(size) > 9 or int(size) > 26 << 20:
            return JSONResponse({"error": {"code": "PAYLOAD_TOO_LARGE",
                                           "message": "bounded upload required"}}, 413)
    return await call_next(request)


@app.exception_handler(HTTPException)
async def http_error(request, exc):
    return JSONResponse({"error": exc.detail}, exc.status_code)


@app.exception_handler(RequestValidationError)
async def invalid_request(request, exc):
    return JSONResponse({"error": {"code": "INVALID_AUDIO", "message": "invalid audio request"}}, 400)


@contextmanager
def inference():
    if not lock.acquire(timeout=2):
        raise failure(503, "SIDECAR_BUSY", "device busy")
    try:
        yield
    except HTTPException:
        raise
    except Exception:
        raise failure(503, "INFERENCE_FAILED", "check model assets and device") from None
    finally:
        lock.release()


def generation(model):
    name = MODELS[model]
    root = ROOT / (model if model in WHISPER else name)
    if not root.is_dir():
        files = [ROOT / (name if model in WHISPER else name + ".tar.bz2")]
    elif model in WHISPER:
        files = [root / "model.bin", root / "config.json", root / "tokenizer.json"]
    elif name == SENSE:
        files = [root / "tokens.txt", root / ("model.int8.onnx" if (root / "model.int8.onnx").is_file() else "model.onnx")]
    else:
        if not (root / "espeak-ng-data").is_dir():
            return None
        files = [root / f for f in ("model.onnx", "tokens.txt", "voices.bin", "lexicon-zh.txt", "lexicon-us-en.txt")]
        files.extend(sorted(root.glob("*.fst")))
    digest = hashlib.sha256()
    for path in files:
        if not path.is_file() or not path.stat().st_size:
            return None
        st = path.stat()
        digest.update(f"{path}:{st.st_ino}:{st.st_size}:{st.st_mtime_ns}".encode())
    return digest.hexdigest()[:16]


def assets(name, revision):
    directory = ROOT / name
    if directory.is_dir():
        return directory
    directory = Path(scratch.name) / (name + revision)
    if not directory.exists():
        for old in Path(scratch.name).glob(name + "*"):
            shutil.rmtree(old)
        with tempfile.TemporaryDirectory(dir=scratch.name) as tmp:
            with tarfile.open(ROOT / f"{name}.tar.bz2", "r:bz2") as archive:
                total = 0
                for member in archive:
                    total += member.size
                    if total > 2 << 30 or not (member.isfile() or member.isdir()):
                        raise ValueError("invalid model archive")
                    archive.extract(member, tmp, filter="data")
            (Path(tmp) / name).rename(directory)
    return directory


def cuda_available():
    # Query the NVIDIA driver directly. The Python ONNX Runtime package may
    # be CPU-only even when Sherpa ships its own CUDA-enabled native runtime.
    try:
        driver = ctypes.CDLL("libcuda.so.1")
        count = ctypes.c_int()
        return (driver.cuInit(0) == 0 and driver.cuDeviceGetCount(ctypes.byref(count)) == 0
                and count.value > 0)
    except (AttributeError, OSError):
        return False


def load_engine(model, language, revision):
    if model in WHISPER:
        backend, engine = recognizer(model, language, revision, "cpu")
        return backend, engine, engine.model.device if backend == "ct2" else "cpu"

    def build(provider):
        if model == "kokoro-zh":
            return "kokoro", synthesizer(revision, provider)
        return recognizer(model, language, revision, provider)

    if os.getenv("SHERPA_PROVIDER", "auto").lower() in ("cuda", "auto") and cuda_available():
        try:
            backend, engine = build("cuda")
            # CPU-only Sherpa wheels silently ignore provider=cuda. Verify
            # that Sherpa's native runtime actually loaded its CUDA plugin.
            if any("sherpa_onnx" in line and "libonnxruntime_providers_cuda.so" in line
                   for line in Path("/proc/self/maps").read_text().splitlines()):
                return backend, engine, "cuda"
        except Exception:
            pass
    return (*build("cpu"), "cpu")


def get_engine(model, language=None):
    revision = generation(model) if model in MODELS else None
    if not revision:
        loaded.pop(model, None)
        raise failure(503, "MODEL_NOT_FOUND", "model files missing")
    if model in WHISPER and (ROOT / model).is_dir():
        language = None  # CT2 accepts the hint at transcription time.
    if model not in loaded or loaded[model][:2] != (revision, language):
        loaded.pop(model, None)
        try:
            backend, engine, device = load_engine(model, language, revision)
            if backend == "kokoro" and engine.num_speakers < 1:
                raise ValueError("empty speaker bank")
        except Exception:
            raise failure(503, "MODEL_NOT_FOUND", "model cannot be loaded") from None
        loaded[model] = revision, language, backend, engine, device
    return loaded[model]


@app.get("/health")
def health():
    models = {}
    with lock:
        for model in MODELS:
            info = models[model] = dict(installed=False, loadable=False,
                                        execution_provider="", loaded_generation="")
            try:
                info["installed"] = bool(generation(model))
                language = loaded[model][1] if model in loaded else None
                rev, _, _, _, device = get_engine(model, language)
                info.update(loadable=True, execution_provider=device, loaded_generation=rev)
            except (HTTPException, OSError):
                continue
    devices = {m["execution_provider"] for m in models.values() if m["loadable"]}
    return {"status": "ok", "models": models,
            "provider_device": "mixed" if len(devices) > 1 else next(iter(devices), "")}


def ffmpeg(data, *options):
    try:
        return subprocess.run(
            ["ffmpeg", "-nostdin", "-v", "error", "-protocol_whitelist", "pipe",
             "-i", "pipe:0", "-vn", *options, "pipe:1"],
            input=data, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
            timeout=15, check=True,
        ).stdout
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
        raise failure(400, "INVALID_AUDIO", "audio conversion failed") from None


def recognizer(model, language, revision, provider):
    if model == "sensevoice-small":
        import sherpa_onnx as sherpa

        root = assets(SENSE, revision)
        weights = root / "model.int8.onnx"
        if not weights.is_file():
            weights = root / "model.onnx"
        return "sense", sherpa.OfflineRecognizer.from_sense_voice(
            model=str(weights), tokens=str(root / "tokens.txt"), num_threads=4,
            language=language or "auto", use_itn=True, provider=provider,
        )
    directory = ROOT / model
    if directory.is_dir():
        from faster_whisper import WhisperModel

        return "ct2", WhisperModel(
            str(directory), device=os.getenv("WHISPER_DEVICE", "auto"),
            compute_type="auto", local_files_only=True,
        )
    # The gateway catalog publishes whisper.cpp GGML, not CTranslate2.
    from pywhispercpp.model import Model

    weights = ROOT / WHISPER[model]
    return "ggml", Model(str(weights), language=language or "auto", print_realtime=False)


def decode_audio(raw):
    if len(raw) > 25 << 20:
        raise failure(413, "PAYLOAD_TOO_LARGE", "recording too large")
    if not raw:
        raise failure(422, "EMPTY_AUDIO", "empty recording")
    samples = None
    if raw.startswith(b"RIFF") and raw[8:12] == b"WAVE":
        try:
            with wave.open(io.BytesIO(raw)) as wav:
                if wav.getparams()[:3] == (1, 2, 16000):
                    data = wav.readframes(wav.getnframes())
                    # Non-seekable WAV writers use UINT32_MAX as the data length.
                    streaming = wav.getnframes() == 0x7fffffff
                    if not streaming and len(data) != 2 * wav.getnframes():
                        raise EOFError
                    samples = np.frombuffer(data, dtype="<i2").astype(np.float32) / 32768
        except (wave.Error, EOFError, ValueError):
            raise failure(400, "INVALID_AUDIO", "invalid WAV") from None
    if samples is None:
        pcm = ffmpeg(raw, "-t", "601", "-ar", "16000", "-ac", "1", "-f", "f32le")
        samples = np.frombuffer(pcm, dtype="<f4")
    if not len(samples):
        raise failure(422, "EMPTY_AUDIO", "no audio samples")
    if len(samples) > 600 * 16000:
        raise failure(413, "PAYLOAD_TOO_LARGE", "recording exceeds ten minutes")
    return samples


@app.post("/v1/audio/transcriptions")
def transcribe(file: UploadFile, model: str = Form(), language: str = Form("auto")):
    language = language.lower().split("-")[0]
    if language == "auto":
        language = None
    with inference():
        samples = decode_audio(file.file.read((25 << 20) + 1))
        _, _, backend, engine, _ = get_engine(model, language)
        if backend == "sense":
            stream = engine.create_stream()
            stream.accept_waveform(16000, samples)
            engine.decode_stream(stream)
            text = stream.result.text
        else:
            if backend == "ct2":
                segments, _ = engine.transcribe(samples, language=language)
            else:
                segments = engine.transcribe(samples)
            text = "".join(segment.text for segment in segments)
        return {"text": text.strip()}


def synthesizer(revision, provider):
    import sherpa_onnx as sherpa

    root = assets(KOKORO, revision)
    kokoro = sherpa.OfflineTtsKokoroModelConfig(
        model=str(root / "model.onnx"), voices=str(root / "voices.bin"),
        tokens=str(root / "tokens.txt"), data_dir=str(root / "espeak-ng-data"),
        lexicon=",".join(str(root / f"lexicon-{lang}.txt") for lang in ("zh", "us-en")),
    )
    config = sherpa.OfflineTtsConfig(
        model=sherpa.OfflineTtsModelConfig(kokoro=kokoro, num_threads=4, provider=provider),
        rule_fsts=",".join(str(p) for p in sorted(root.glob("*.fst"))),
    )
    if not config.validate():
        raise ValueError("invalid Kokoro assets")
    return sherpa.OfflineTts(config)


def speaker_id(voice, language, count):
    voice = voice.strip().lower()
    if voice in ("", "alloy"):
        return 0 if language.lower().startswith("en") or count <= 3 else 3
    if voice in NAMES:
        sid = NAMES.index(voice)
    elif voice.isdecimal() and len(voice) <= 10:
        sid = int(voice)
    else:
        sid = -1
    if not 0 <= sid < count:
        raise failure(400, "INVALID_VOICE", "unknown Kokoro speaker")
    return sid


@app.get("/v1/audio/voices")
def voices():
    with inference():
        count = get_engine("kokoro-zh")[3].num_speakers
        entries = []
        for sid in (0, 1, 2, 3, 4, 5, 6, 7, 8, 58, 59, 60, 61, 62, 63):
            if sid >= count:
                continue
            name = NAMES[sid]
            label = ("American English" if sid < 2 else "British English" if sid == 2 else "Mandarin")
            gender = "female" if sid < 58 else "male"
            entries.append(dict(id=str(sid), speaker_id=sid, name=name,
                                gender=gender, language="en" if sid < 3 else "zh",
                                description=f"{label} · {gender} · {name.split('_')[1].title()}"))
        return {"num_speakers": count, "voices": entries,
                "default_voice": str(speaker_id("", "auto", count))}


class Speech(BaseModel):
    model: str
    input: str = Field(min_length=1, max_length=4096)
    voice: str = ""
    response_format: str = "mp3"
    language: str = "auto"


@app.post("/v1/audio/speech")
def speak(req: Speech):
    if req.model != "kokoro-zh":
        raise failure(503, "MODEL_NOT_FOUND", "unknown voice model")
    if req.response_format not in {"mp3", "wav", "opus"}:
        raise failure(400, "INVALID_AUDIO", "unsupported format")
    with inference():
        engine = get_engine(req.model)[3]
        sid = speaker_id(req.voice, req.language, engine.num_speakers)
        audio = engine.generate(req.input, sid=sid, speed=1.0)
        if not len(audio.samples):
            raise failure(422, "EMPTY_AUDIO", "no speech generated")
        buf = io.BytesIO()
        with wave.open(buf, "wb") as wav:
            wav.setparams((1, 2, audio.sample_rate, 0, "NONE", "NONE"))
            wav.writeframes((np.clip(audio.samples, -1, 1) * 32767).astype("<i2").tobytes())
        data, mime = buf.getvalue(), "audio/wav"
        if req.response_format == "mp3":
            data, mime = ffmpeg(data, "-f", "mp3"), "audio/mpeg"
        elif req.response_format == "opus":
            data, mime = ffmpeg(data, "-c:a", "libopus", "-f", "ogg"), "audio/ogg"
        if len(data) > 20 << 20:
            raise failure(413, "PAYLOAD_TOO_LARGE", "audio too large")
        return Response(data, media_type=mime, headers={"Cache-Control": "no-store"})

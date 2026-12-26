"""Private, offline audio adapter. Run one worker per device."""

import io
import os
import subprocess
import tarfile
import tempfile
import threading
import wave
from contextlib import contextmanager
from functools import lru_cache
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


@app.middleware("http")
async def bound_request(request: Request, call_next):
    if request.method == "POST":
        size = request.headers.get("content-length", "")
        if not size.isdecimal() or len(size) > 9 or int(size) > 26 << 20:
            return Response(status_code=413)
    return await call_next(request)


@app.exception_handler(RequestValidationError)
async def invalid_request(request, exc):
    return JSONResponse({"detail": "invalid audio request"}, status_code=422)


@app.get("/health")
def health():
    return {"status": "ok"}


@contextmanager
def inference():
    if not lock.acquire(timeout=2):
        raise HTTPException(503, "device busy")
    try:
        yield
    except HTTPException:
        raise
    except Exception:
        raise HTTPException(503, "inference failed; check model assets and device") from None
    finally:
        lock.release()


def assets(name):
    directory = ROOT / name
    if directory.is_dir():
        return directory
    directory = Path(scratch.name) / name
    if not directory.exists():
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


def ffmpeg(data, *options):
    try:
        return subprocess.run(
            ["ffmpeg", "-nostdin", "-v", "error", "-protocol_whitelist", "pipe",
             "-i", "pipe:0", "-vn", *options, "pipe:1"],
            input=data, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
            timeout=15, check=True,
        ).stdout
    except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
        raise HTTPException(422, "audio conversion failed") from None


@lru_cache(maxsize=1)
def recognizer(model, language):
    if model == "sensevoice-small":
        import sherpa_onnx as sherpa

        root = assets(SENSE)
        weights = root / "model.int8.onnx"
        if not weights.is_file():
            weights = root / "model.onnx"
        return "sense", sherpa.OfflineRecognizer.from_sense_voice(
            model=str(weights), tokens=str(root / "tokens.txt"), num_threads=4,
            language=language or "auto", use_itn=True,
        )
    if model not in WHISPER:
        raise HTTPException(400, "unknown transcription model")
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
    if not weights.is_file():
        raise HTTPException(503, "missing Whisper weights")
    return "ggml", Model(str(weights), language=language or "auto", print_realtime=False)


@app.post("/v1/audio/transcriptions")
def transcribe(file: UploadFile, model: str = Form(), language: str = Form("auto")):
    language = language.lower().split("-")[0]
    if language == "auto":
        language = None
    with inference():
        raw = file.file.read((25 << 20) + 1)
        if len(raw) > 25 << 20:
            raise HTTPException(413, "recording too large")
        pcm = ffmpeg(raw, "-t", "601", "-ar", "16000", "-ac", "1", "-f", "f32le")
        samples = np.frombuffer(pcm, dtype="<f4")
        if not 0 < len(samples) <= 600 * 16000:
            raise HTTPException(422, "expected up to ten minutes of audio")
        backend, engine = recognizer(model, language)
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


@lru_cache(maxsize=1)
def synthesizer():
    import sherpa_onnx as sherpa

    root = assets(KOKORO)
    kokoro = sherpa.OfflineTtsKokoroModelConfig(
        model=str(root / "model.onnx"), voices=str(root / "voices.bin"),
        tokens=str(root / "tokens.txt"), data_dir=str(root / "espeak-ng-data"),
        lexicon=",".join(str(root / f"lexicon-{lang}.txt") for lang in ("zh", "us-en")),
    )
    config = sherpa.OfflineTtsConfig(
        model=sherpa.OfflineTtsModelConfig(kokoro=kokoro, num_threads=4),
        rule_fsts=",".join(str(p) for p in sorted(root.glob("*.fst"))),
    )
    if not config.validate():
        raise HTTPException(503, "invalid Kokoro assets")
    return sherpa.OfflineTts(config)


class Speech(BaseModel):
    model: str
    input: str = Field(min_length=1, max_length=4096)
    voice: str = "alloy"
    response_format: str = "mp3"
    language: str = "auto"


@app.post("/v1/audio/speech")
def speak(req: Speech):
    if req.model != "kokoro-zh" or req.response_format not in {"mp3", "wav", "opus"}:
        raise HTTPException(400, "unsupported model or format")
    with inference():
        engine = synthesizer()
        sid = int(req.voice) if req.voice.isdecimal() else 0
        if sid >= engine.num_speakers:
            raise HTTPException(400, "unknown speaker")
        audio = engine.generate(req.input, sid=sid, speed=1.0)
        if not len(audio.samples):
            raise HTTPException(422, "no speech generated")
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
            raise HTTPException(413, "audio too large")
        return Response(data, media_type=mime, headers={"Cache-Control": "no-store"})

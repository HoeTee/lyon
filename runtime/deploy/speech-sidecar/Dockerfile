FROM python:3.11-slim AS cpu
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 LYON_SPEECH_MODELS_DIR=/models HF_HUB_OFFLINE=1
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg libgomp1 \
    && rm -rf /var/lib/apt/lists/*
RUN pip install --no-cache-dir 'fastapi>=0.115,<1' 'uvicorn>=0.32,<1' 'python-multipart>=0.0.20,<1' \
    'sherpa-onnx>=1.12,<2' 'faster-whisper>=1.1,<2' 'pywhispercpp>=1.3,<2' 'numpy>=1.26,<3'
WORKDIR /app
COPY server.py .
USER 65532:65532
EXPOSE 8091
CMD ["uvicorn", "server:app", "--host", "0.0.0.0", "--port", "8091", "--no-access-log", "--limit-concurrency", "12"]

FROM cpu AS cuda
USER root
RUN pip uninstall -y sherpa-onnx sherpa-onnx-core && pip install --no-cache-dir \
    'https://huggingface.co/csukuangfj2/sherpa-onnx-wheels/resolve/main/cuda/1.12.40/sherpa_onnx-1.12.40+cuda12.cudnn9-cp311-cp311-linux_x86_64.whl' \
    'nvidia-cuda-runtime-cu12<13' 'nvidia-cufft-cu12<12' 'nvidia-curand-cu12<11' 'nvidia-cublas-cu12<13' 'nvidia-cudnn-cu12>=9,<10'
ENV LD_LIBRARY_PATH=/usr/local/lib/python3.11/site-packages/nvidia/cuda_runtime/lib:/usr/local/lib/python3.11/site-packages/nvidia/cufft/lib:/usr/local/lib/python3.11/site-packages/nvidia/curand/lib:/usr/local/lib/python3.11/site-packages/nvidia/cublas/lib:/usr/local/lib/python3.11/site-packages/nvidia/cudnn/lib:/usr/local/nvidia/lib:/usr/local/nvidia/lib64
USER 65532:65532

FROM cpu AS default

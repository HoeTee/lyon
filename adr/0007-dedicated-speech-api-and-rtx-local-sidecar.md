# ADR-0007: 独立语音协议 `/v1/speech/*`、本地 RTX GPU 语音 Sidecar 与双腿独立选路

- **状态**：Accepted
- **日期**：2026-12-27

## 背景
早期语音能力直接复用聊天 LLM 的 `/v1/providers` 与默认 OpenAI 音频假定，导致三大缺陷：
1. 火山豆包原生语音（Seed-ASR / Seed-TTS）使用 `openspeech.bytedance.com/api/v3/...` 与分腿 `X-Api-Resource-Id`，与通用 LLM 通道不兼容；
2. 用户部署本地 RTX GPU 语音模型（`SenseVoice`、`Whisper`、`Kokoro-82M-v1.1-zh`）后，客户端 Auto 模式仍只检查启用的 LLM，无视就绪的本地模型；
3. 通话播放创建异步挂起的 `AudioContext` 接管 `<audio>`，导致扬声器静默无声，且 `Kokoro` 上游 103 个真实中英文音色全被折叠到 `sid=0`。

## 决策
1. **独立语音管理与能力探测面**：在 `contracts/v1/openapi.yaml` 冻结 `/v1/speech/models`、`/v1/speech/providers`、`/v1/speech/capabilities`、`/v1/audio/voices` 及 `/v1/threads/{tid}/voice-calls`；STT 与 TTS 按腿独立路由，互不覆盖。
2. **自托管 GPU Sidecar + 真实音色发现**：`runtime/deploy/speech-sidecar/` 提供独立推理进程，支持 16 kHz mono `.wav` 快速路径（免 ffmpeg 转码）、真实 `Kokoro-82M-v1.1-zh` 多音色目录（`/v1/audio/voices` 按实际 `voices.bin` 过滤）与细分 4xx/5xx 结构化错误码；Gateway 仅在真实网络/5xx 时报告 `LOCAL_SIDECAR_UNREACHABLE`。
3. **火山双 Resource ID 与用户级选择隔离**：火山豆包拆分为独立可选的 `asr_resource_id` 与 `tts_resource_id`；共享模型磁盘资产与用户级活跃模型/语言偏好分离，禁止非管理员删除共享权重。
4. **客户端零静默播放与行内听写事务**：统一音频输出协调器在用户手势时预解锁共享 `AudioContext`，挂起或分析器失败自动回退直连 `<audio>`；行内听写保持 `<textarea>` 全程可见可编辑，Browser `interimResults` 与本地 16 kHz 滚动 WAV 窗口实时上屏，`■` 保留草稿、`↑` 立刻停止并发送。

## 护栏
- 绝不向客户端暴露伪造音色名或未安装模型；`kokoro-zh` 体积按真实 ~365 MB 披露。
- 回归测试必须覆盖真实语音往返（Kokoro → SenseVoice）与 Gateway `-race` 路由单测。

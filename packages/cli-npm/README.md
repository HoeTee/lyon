# `lyonbruv` (npm Launcher)

通过 npm 一键安装并运行 **Lyon Bruv** 原生 Go CLI/TUI（支持 Windows / macOS / Linux，`x64` 与 `arm64`），安装时自动从 `https://github.com/HoeTee/lyon/releases` 下载对应平台静态二进制并做 SHA-256 校验。

## 用户安装使用

```bash
npm install -g lyonbruv
lyonbruv
```

或免安装直接运行：

```bash
npx lyonbruv
```

> 可通过环境变量 `LYONBRUV_DOWNLOAD_BASE` 指定内网或镜像下载地址（需同时提供对应平台二进制和 `SHA256SUMS`）。

## 维护者手动发布到 npm（首次创建 public package）

无需把 `NPM_TOKEN` 交给 GitHub，在本地终端执行两行即可：

```bash
cd packages/cli-npm
npm login
npm publish --access public
```

> 请先确保 GitHub Releases 已发布与 `package.json` 中 `version` 对应的 `v<version>` Tag（含全平台 `lyonbruv-*` 与 `SHA256SUMS`）。

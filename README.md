# m3u8-downloader

用一条命令下载 HLS 视频。自动选择清晰度，并发下载 TS 分片，按播放顺序写入文件。中途断开后，重新运行原命令即可从上次保存的进度继续。

[下载发行版](https://github.com/llychao/m3u8-downloader/releases) · [查看源码](https://github.com/llychao/m3u8-downloader) · [安卓版](https://github.com/llychao/m3u8-tool) · [MIT 许可](https://github.com/llychao/m3u8-downloader/blob/master/LICENSE)

[![终端下载实测：50% 时预计 572.54 MiB，完成后实际为 583.16 MiB](assets/download.png)](assets/download.png)

**1,769 个分片 · 583.16 MiB · 81.38 秒**

上图来自一次 360p、8 并发下载的真实日志。进度按已写入的分片数计算。各片大小不同，预计总大小会随下载进度变化。

## 快速开始

只需提供一个可访问的 M3U8 地址。将下面的示例地址换成你有权下载的播放列表。

```bash
./m3u8-downloader -u "https://example.org/video/index.m3u8"
```

默认输出到当前目录的 `movie.mp4`。**文件内容是 MPEG-TS**，扩展名沿用旧版约定。需要标准 MP4 时，见下方的转封装命令。

### 安装与编译

- **下载使用**　从 [Releases](https://github.com/llychao/m3u8-downloader/releases) 选择对应系统和架构的文件。示例假设已将程序改名为 `m3u8-downloader`。Linux 和 macOS 首次运行前可执行 `chmod +x ./m3u8-downloader`。
- **Windows**　将程序改名为 `m3u8-downloader.exe`，在 PowerShell 中使用 `.\m3u8-downloader.exe`。
- **源码编译**　使用 Go 1.16 或更高版本。在源码目录运行以下命令，只需要一个 Go 文件和标准库。

```bash
go build -o m3u8-downloader m3u8-downloader.go
```

本文对应新版源码。发行版的功能可能不同，运行 `./m3u8-downloader -h` 查看当前版本支持的参数。

## 常用示例

### 选择清晰度和输出目录

主播放列表默认选分辨率最高的版本。下面的命令选择 720p，使用 8 个并发任务，写入 `videos/trip.mp4`。

```bash
./m3u8-downloader -u "https://example.org/master.m3u8" \
  -height 720 -n 8 -sp videos -o trip
```

### 指定来源页并保留分片

如果服务要求提供来源页，把实际播放页地址传给 `-referer`。使用 `-r=false` 后，除合并文件外，还会保留 `lesson/00001.ts` 等分片。

```bash
./m3u8-downloader -u "https://cdn.example.org/lesson/index.m3u8" \
  -referer "https://example.org/lesson" -o lesson -r=false
```

### 转为标准 MP4

如果播放器无法识别文件，且音视频编码兼容 MP4，可使用 [FFmpeg](https://ffmpeg.org/) 重新封装。以下命令保留原文件，不重新编码。

```bash
ffmpeg -i movie.mp4 -c copy -movflags +faststart movie-remux.mp4
```

## 参数速查

| 参数 | 默认值 | 用途 |
| --- | --- | --- |
| `-u` | 必填 | HTTP 或 HTTPS 播放列表地址 |
| `-height` | `0` | 主列表自动选最高分辨率，也可指定高度，如 `720` |
| `-n` | `24` | 并发下载数。遇到限流时可调低 |
| `-o` | `movie` | 输出文件名，不含目录和扩展名 |
| `-sp` | 当前目录 | 输出目录 |
| `-r` | `true` | 默认仅保存合并文件。用 `-r=false` 额外保留分片 |
| `-referer` | 播放列表站点 | HTTP 来源页地址 |
| `-ua` | 内置值 | 自定义 User-Agent |
| `-c` | 空 | 仅向同源地址发送的 Cookie，请勿公开 |
| `-ht` | `v1` | 相对路径以列表目录为基准，`v2` 则以站点根目录为基准 |
| `-s` | `0` | 非零时跳过 TLS 证书验证，有安全风险 |

## 常见问题

### 怎样断点续传？

保留同目录下的 `.part` 和 `.resume` 文件，使用相同参数重新运行。每写入 64 个分片会保存一次进度。强制中断后，最近一批可能需要重新下载。播放列表内容或解析地址改变时会重新开始。

### 收到 HTTP 403 怎么办？

先看报错发生在播放列表、密钥还是分片请求。确认链接未过期且账号有访问权限。如果服务要求来源页，检查 `-referer`。分享日志前请删除 Cookie 和链接中的签名参数。

### 分片以 .jpeg 结尾也能下载吗？

文件扩展名不能确定实际格式。只要响应内容是有效的 TS 分片，就可以按顺序合并。普通 JPEG 图片无法作为视频分片播放。

### 支持哪些播放列表？

支持由独立 TS 分片组成的媒体列表、多清晰度主列表，以及 AES-128 CBC 加密分片。程序只读取当前列表，不会持续录制直播。暂不支持独立音轨合并、fMP4 初始化段和字节范围分片。

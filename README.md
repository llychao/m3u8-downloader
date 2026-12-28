# m3u8-downloader

拿到一个 `.m3u8` 地址，打开一看，里面又是几百上千个小文件。难道要一个个下？😆

[下载最新版](https://github.com/llychao/m3u8-downloader/releases/latest) · [下载经典版 v2.2.5](https://github.com/llychao/m3u8-downloader/releases/tag/v2.2.5) · [安卓版](https://github.com/llychao/m3u8-tool)

把地址交给它就行。选清晰度、下载分片、按顺序拼成一个文件，它来干。你只要记住一个参数 **`-u`**。

```bash
./m3u8-downloader -u "https://example.org/video/index.m3u8"
```

[![一次真实下载的进度条，点击看大图](assets/download.png)](assets/download.png)

这次一共 **1,769 片**，8 个并发，花了 **81.38 秒**。下到一半时估了 572.54 MiB，最后是 583.16 MiB。每片大小有差别，所以进度条里的「共约」会跟着变。

## 下哪个版本？

第一次用，选[最新版](https://github.com/llychao/m3u8-downloader/releases/latest)。想选画质、看剩余时间，或者下到一半接着下，也选它。

**想用老版？** [点这里下载 v2.2.5](https://github.com/llychao/m3u8-downloader/releases/tag/v2.2.5)，展开页面下方的 **Assets**，按系统选文件。想翻翻当年怎么写的，还有[老版源码和说明](https://github.com/llychao/m3u8-downloader/tree/v2.2.5)。下面的用法按新版来，老版请看它自己的 `-h`。

| 你的电脑 | 在 Assets 里找这个文件 |
| --- | --- |
| Windows，常见的 Intel / AMD 64 位电脑 | `m3u8-windows-amd64.exe` |
| Mac，苹果 M 系列芯片 | `m3u8-darwin-arm64` |
| Mac，Intel 芯片 | `m3u8-darwin-amd64` |
| Linux，x86-64 | `m3u8-linux-amd64` |

Windows 和 Linux 还有 ARM64 和 32 位 x86 版，文件名分别带 `arm64` 和 `386`。只想运行程序的话，跳过 `Source code` 那两个压缩包就行。

## 下好了，怎么跑？

在下载目录打开终端。把示例网址换成你有权下载的播放列表地址，**两边的引号留着**，网址里有 `&` 也不怕。

**Windows**　把文件改名为 `m3u8-downloader.exe`，在 PowerShell 里运行：

```powershell
.\m3u8-downloader.exe -u "https://example.org/video/index.m3u8"
```

**macOS / Linux**　把文件改名为 `m3u8-downloader`，第一次运行前给它执行权限：

```bash
chmod +x ./m3u8-downloader
./m3u8-downloader -u "https://example.org/video/index.m3u8"
```

下完就在当前目录找 `movie.mp4`。再下一个记得用 `-o` 换个名字，免得覆盖上一个。

## 几个常用招数

**想要 720p，放到 videos 目录，叫 trip.mp4。** 加上 `-height 720 -sp videos -o trip`。不指定画质时，程序会挑主列表里分辨率最高的那份。

```bash
./m3u8-downloader -u "https://example.org/master.m3u8" -height 720 -sp videos -o trip
```

**下载总是被限速？** 先把并发从默认的 24 调到 8 试试。想把每一小片也留下来，加 `-r=false`，就能在 `movie` 目录里看到 `00001.ts`、`00002.ts`……

```bash
./m3u8-downloader -u "https://example.org/index.m3u8" -n 8 -r=false
```

**网页能播，下载却报 403？** 先检查链接有没有过期、账号有没有权限。如果网站要求来源页，`-u` 填播放列表地址，`-referer` 填你打开的播放页地址。

```bash
./m3u8-downloader -u "https://cdn.example.org/lesson/index.m3u8" -referer "https://example.org/lesson"
```

## 还有几个容易踩的坑

**断网了，得从头下吗？** 保留 `.part` 和 `.resume` 文件，重新跑原来的命令。每写完 64 片会记一次进度，突然关机可能要补下最近几片。清单内容或解析地址变了，就会重新下载。

**分片怎么叫 `.jpeg`？** 有些地址看起来像图片，里面装的却是 TS 视频。能不能拼，要看实际内容。真给一张照片，程序可没法把它变成电影。

**文件叫 `.mp4`，播放器却打不开？** 为了兼容老版，文件名沿用了 `.mp4`，里面还是拼好的 MPEG-TS。需要标准 MP4 时，如果音视频编码兼容，可以用 [FFmpeg](https://ffmpeg.org/) 换个封装，原文件照样保留：

```bash
ffmpeg -i movie.mp4 -c copy -movflags +faststart movie-remux.mp4
```

**能一直录直播吗？** 程序只下载这次读到的清单。支持独立 TS 分片和 AES-128 CBC 解密，暂不支持持续录制、独立音轨合并、fMP4 初始化段和字节范围分片。

## 想自己改两行？

用 Go 1.16 或更高版本，整个程序就[一个 Go 文件](m3u8-downloader.go)，用的都是标准库。在源码目录执行：

```bash
go build -o m3u8-downloader m3u8-downloader.go
```

从 `run()` 开始读。想知道怎么选画质，看 `chooseVariant`。想知道第 2 片比第 1 片先下完，为什么视频顺序没乱，看 `downloadInOrder`。想改进度条，看 `progress` 的 `show` 方法。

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

[项目主页](https://github.com/llychao/m3u8-downloader) · [反馈问题](https://github.com/llychao/m3u8-downloader/issues) · [MIT 许可](https://github.com/llychao/m3u8-downloader/blob/master/LICENSE)

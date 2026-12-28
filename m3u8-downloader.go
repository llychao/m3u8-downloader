// @author:llychao<lychao_vip@163.com>
// @contributor: Junyi<me@junyi.pw>
// @date:2020-02-18
//
// 第一次看代码？从 run 开始。把 M3U8 当成一张清单，TS 就是清单里的一小段视频。
// 有些清单只列了 360p、720p 等选项。先选一份，再顺着里面的地址下载。
// 示例：go run m3u8-downloader.go -u https://example.org/video/index.m3u8 -n 8 -o demo
// 中断后使用相同参数重试即可续传。不要让多个进程同时写入同一个输出路径。
// 为兼容旧版沿用 .mp4 扩展名，文件内容仍为 TS 拼接流，程序不负责转封装。
package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// 命令行参数
	urlFlag        = flag.String("u", "", "媒体播放列表地址(http(s)://url/xx/xx/index.m3u8)")
	heightFlag     = flag.Int("height", 0, "主播放列表的视频高度，例如 360、720；默认选择最高分辨率")
	workersFlag    = flag.Int("n", 24, "并发下载数，遇到限流时可调低")
	hostModeFlag   = flag.String("ht", "v1", "相对路径基准，v1 为播放列表所在目录，v2 为站点根目录")
	nameFlag       = flag.String("o", "movie", "输出文件名，不含目录和扩展名")
	uaFlag         = flag.String("ua", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_13_6) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/79.0.3945.88 Safari/537.36", "自定义 HTTP User-Agent，默认沿用原版")
	refererFlag    = flag.String("referer", "", "自定义来源页地址，留空使用播放列表的站点地址")
	cookieFlag     = flag.String("c", "", "向播放列表同源地址发送的 Cookie")
	mergedOnlyFlag = flag.Bool("r", true, "仅保存合并文件，使用 -r=false 额外保留 TS 分片")
	insecureFlag   = flag.Int("s", 0, "非零时跳过 TLS 证书验证，存在安全风险")
	dirFlag        = flag.String("sp", "", "输出目录，留空使用当前目录")
)

// segment 保存解析到该分片时生效的加密参数。block 为 nil 表示明文。
// IV 用数组按值复制，后续分片更新序号时不会改动已入队的 IV。
type segment struct {
	address string
	block   cipher.Block
	iv      [16]byte
}

// downloader 在同一次下载中共享 HTTP 客户端和连接池。
type downloader struct {
	client *http.Client
	origin string
}

func main() {
	flag.Parse()
	start := time.Now()
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "下载失败:", err)
		os.Exit(1)
	}
	fmt.Printf("下载完成  %s.mp4  ·  总耗时 %.2f 秒\n", filepath.Join(*dirFlag, *nameFlag), time.Since(start).Seconds())
}

// run 把一次下载分成四步。只想了解程序怎么跑，先读完这里就够了。
func run() error {
	// 1. 检查命令行参数，准备一个能反复使用的 HTTP 客户端。
	u, err := checkFlags()
	if err != nil {
		return err
	}
	d := newDownloader(u)
	defer d.client.CloseIdleConnections()

	// 2. 选清晰度。地址已经指向分片清单时，直接用这份清单。
	var body bytes.Buffer
	base, playlist, err := d.mediaPlaylist(u, &body)
	if err != nil {
		return err
	}

	// 3. 按播放顺序列出每一片的地址和解密信息。
	list, err := d.parseSegments(base, playlist)
	if err != nil {
		return err
	}

	// 4. 边下边合并。同名视频可能来自不同地址，断点要按原始清单和地址区分。
	path := filepath.Join(*dirFlag, *nameFlag)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	id := sha256.Sum256(append(body.Bytes(), base.String()...))
	return d.download(list, path, fmt.Sprintf("%x", id))
}

// 文件名归 -o 管，目录归 -sp 管。参数有误时先报错，不发请求。
func checkFlags() (*url.URL, error) {
	u, err := url.Parse(*urlFlag)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("请通过 -u 指定 HTTP(S) 播放列表")
	}
	name := *nameFlag
	badName := name == "" || name == "." || name == ".." || filepath.Base(name) != name || filepath.IsAbs(name)
	badHostMode := *hostModeFlag != "v1" && *hostModeFlag != "v2"
	if *heightFlag < 0 || *workersFlag < 1 || badHostMode || badName {
		return nil, fmt.Errorf("请检查 -height、-n、-ht 和 -o 参数")
	}
	if *refererFlag != "" {
		ref, err := url.Parse(*refererFlag)
		if err != nil || ref.Host == "" || ref.User != nil || (ref.Scheme != "http" && ref.Scheme != "https") {
			return nil, fmt.Errorf("-referer 需要不含用户名密码的 HTTP(S) 地址")
		}
	}
	return u, nil
}

func newDownloader(u *url.URL) *downloader {
	// 克隆默认配置以保留代理等设置。空闲连接池按并发数配置，减少重复握手。
	// 实际并发请求数量由 downloadInOrder 中的工作协程控制。
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = *workersFlag
	tr.MaxIdleConns = *workersFlag
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: *insecureFlag != 0}
	d := &downloader{
		client: &http.Client{Transport: tr, Timeout: 60 * time.Second},
		origin: u.Scheme + "://" + u.Host,
	}
	// net/http 默认允许向子域转发 Cookie。这里对重定向也执行 -c 的同源限制。
	d.client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("重定向次数过多")
		}
		if !d.sameOrigin(req.URL) {
			req.Header.Del("Cookie")
		}
		return nil
	}
	return d
}

// 主列表中的 CODECS 值可能包含逗号，只提取需要的数字属性。
var resolutionRE = regexp.MustCompile(`(?:^|,)RESOLUTION=[0-9]+x([0-9]+)(?:,|$)`)
var bandwidthRE = regexp.MustCompile(`(?:^|,)BANDWIDTH=([0-9]+)(?:,|$)`)

func numericAttr(re *regexp.Regexp, attrs string) int {
	if match := re.FindStringSubmatch(attrs); match != nil {
		n, err := strconv.Atoi(match[1])
		if err == nil {
			return n
		}
	}
	return 0
}

// mediaPlaylist 逐层跟随选中的清晰度，限制层数以防列表互相引用。
// 每层都使用重定向后的地址解析相对路径，最后一层才交给分片解析器。
func (d *downloader) mediaPlaylist(u *url.URL, body *bytes.Buffer) (*url.URL, string, error) {
	for depth := 0; depth < 4; depth++ {
		base, err := d.fetch(context.Background(), u.String(), body)
		if err != nil {
			return nil, "", fmt.Errorf("获取播放列表失败：%w", err)
		}
		playlist := strings.TrimSpace(strings.TrimPrefix(body.String(), "\uFEFF"))
		lines := strings.Split(playlist, "\n")
		if strings.TrimSpace(lines[0]) != "#EXTM3U" {
			return nil, "", fmt.Errorf("播放列表缺少 #EXTM3U 文件头，请检查地址和访问权限")
		}
		if *hostModeFlag == "v2" {
			base.Path = "/"
			base.RawPath = ""
		}
		best, master := chooseVariant(lines)
		if !master {
			return base, playlist, nil
		}
		if best.uri == "" {
			return nil, "", fmt.Errorf("主播放列表没有匹配的版本，请检查 -height")
		}
		if strings.Contains(playlist, "#EXT-X-MEDIA:TYPE=AUDIO") && strings.Contains(playlist, "AUDIO=") {
			return nil, "", fmt.Errorf("暂不支持独立音轨，请选择含音频的媒体播放列表")
		}
		u, err = base.Parse(best.uri)
		if err != nil {
			return nil, "", err
		}
		if best.height > 0 {
			fmt.Printf("已选择 %dp，标称带宽 %d kbps\n", best.height, best.rate/1000)
		}
	}
	return nil, "", fmt.Errorf("播放列表嵌套过深或循环引用")
}

type variant struct {
	uri          string
	height, rate int
}

// 例如一行写着 RESOLUTION=1280x720，下一行就是 720p 的播放列表地址。
// 没有 STREAM-INF 标签，说明已经到了分片清单。找不到指定画质则另行报错。
func chooseVariant(lines []string) (variant, bool) {
	best := variant{height: -1, rate: -1}
	master := false
	for i, line := range lines {
		const prefix = "#EXT-X-STREAM-INF:"
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		master = true
		attrs := strings.TrimPrefix(line, prefix)
		height, rate := numericAttr(resolutionRE, attrs), numericAttr(bandwidthRE, attrs)
		if *heightFlag != 0 && height != *heightFlag {
			continue
		}
		if i+1 >= len(lines) {
			continue
		}
		uri := strings.TrimSpace(lines[i+1])
		if uri == "" || strings.HasPrefix(uri, "#") {
			continue
		}
		// 同一高度优先选择带宽较高的版本。没有分辨率信息时仅比较带宽。
		if height > best.height || (height == best.height && rate > best.rate) {
			best = variant{uri: uri, height: height, rate: rate}
		}
	}
	return best, master
}

// sameOrigin 对协议和主机（含端口）做严格匹配，防止手动提供的 Cookie 泄露给其他站点。
func (d *downloader) sameOrigin(u *url.URL) bool {
	return strings.EqualFold(u.Scheme+"://"+u.Host, d.origin)
}

// fetch 将完整响应读入调用方独占的缓冲区，返回重定向后的最终地址。
// 播放列表中的相对路径需要以这个地址为基准解析。
func (d *downloader) fetch(ctx context.Context, address string, b *bytes.Buffer) (*url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	// 恢复原版内容协商参数。连接复用与 gzip 解压交由 Transport 管理，
	// 不声明支持任意压缩格式，以免收到无法直接解析的压缩字节。
	req.Header.Set("User-Agent", *uaFlag)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9, en;q=0.8, de;q=0.7, *;q=0.5")
	ref := *refererFlag
	if ref == "" {
		ref = d.origin
	}
	req.Header.Set("Referer", ref)
	if *cookieFlag != "" && d.sameOrigin(req.URL) {
		req.Header.Set("Cookie", *cookieFlag)
	}
	// 首次请求失败后最多重试四次，依次等待 100、200、400、800 毫秒。
	// 等待期间也监听取消信号，以便其他分片失败时及时退出。
	for _, waitMS := range [...]int{0, 100, 200, 400, 800} {
		if waitMS > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(waitMS) * time.Millisecond):
			}
		}
		var res *http.Response
		res, err = d.client.Do(req)
		if err != nil {
			continue
		}
		if res.StatusCode != 200 {
			res.Body.Close()
			err = fmt.Errorf("%s 返回 HTTP %s", res.Request.URL.Host, res.Status)
			if res.StatusCode == http.StatusForbidden {
				return nil, fmt.Errorf("%w，访问被拒绝，请检查链接有效期、来源页和访问权限", err)
			}
			// 请求超时、限流和服务端错误可能自行恢复；其他客户端错误直接返回。
			if res.StatusCode < 500 && res.StatusCode != 429 && res.StatusCode != 408 {
				break
			}
			continue
		}
		// 丢弃上次失败留下的部分响应并复用容量。只为较小的已知长度提前分配空间。
		// 额外留出 ReadFrom 的最小读取空间，避免确认 EOF 时再次扩容。
		b.Reset()
		if res.ContentLength > 0 && res.ContentLength <= 8<<20 {
			b.Grow(int(res.ContentLength) + 512)
		}
		_, err = b.ReadFrom(res.Body)
		res.Body.Close()
		if err != nil {
			continue
		}
		if b.Len() == 0 {
			err = io.ErrUnexpectedEOF
			continue
		}
		// 分片和密钥也可能收到状态码为 200 的 HTML 错误页。
		// 按实际内容识别，兼容把合法播放列表标错 MIME 类型的服务器。
		if strings.HasPrefix(http.DetectContentType(b.Bytes()), "text/html") {
			return nil, fmt.Errorf("%s 返回了 HTML 页面（HTTP 200）", res.Request.URL.Host)
		}
		return res.Request.URL, nil
	}
	return nil, err
}

// parseSegments 逐行读清单。# 开头的是说明，普通行才是分片地址。
// 例如第一个序号是 99，连续读到 a.ts、b.ts 时，它们的序号就是 99、100。
// 混入媒体列表的主列表标签、初始化段和字节范围需要不同的下载方式，此处明确拒绝以免拼出错误文件。
func (d *downloader) parseSegments(base *url.URL, body string) ([]segment, error) {
	var list []segment
	var sequence uint64
	var current segment
	var hasIV bool
	var err error
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			sequence, err = strconv.ParseUint(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"), 10, 64)
			if err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			// 一个 KEY 对后面所有分片生效，直到遇到下一个 KEY。
			current, hasIV, err = d.readKey(base, strings.TrimPrefix(line, "#EXT-X-KEY:"))
			if err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"),
			strings.HasPrefix(line, "#EXT-X-MAP:"),
			strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			return nil, fmt.Errorf("请使用独立 TS 分片的媒体播放列表")
		case line == "", strings.HasPrefix(line, "#"):
			continue
		default:
			u, err := base.Parse(line)
			if err != nil {
				return nil, err
			}
			current.address = u.String()
			if !hasIV {
				// 未指定 IV 时，按 HLS 约定把媒体序号以大端序写入 128 位 IV 的低 64 位。
				binary.BigEndian.PutUint64(current.iv[8:], sequence)
			}
			list = append(list, current)
			sequence++
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("播放列表为空")
	}
	return list, nil
}

// readKey 每次从空白的密钥信息开始，避免沿用上一段的 IV。
// METHOD=NONE 表示从这里开始无需解密。hasIV 表示清单里是否写明了 IV。
func (d *downloader) readKey(base *url.URL, attrs string) (segment, bool, error) {
	var current segment
	var hasIV bool
	var uri, method string
	for len(attrs) > 0 {
		i := strings.IndexByte(attrs, '=')
		if i < 1 {
			return current, false, fmt.Errorf("无效的 KEY 属性")
		}
		name := attrs[:i]
		attrs = attrs[i+1:]
		// 带引号的 URI 内可能包含逗号，应先定位结束引号，再找下一项。
		end := strings.IndexByte(attrs, ',')
		if strings.HasPrefix(attrs, "\"") {
			end = strings.IndexByte(attrs[1:], '"') + 2
			if end == 1 {
				return current, false, fmt.Errorf("KEY 引号未闭合")
			}
		}
		if end < 0 {
			end = len(attrs)
		}
		value := strings.Trim(attrs[:end], "\"")
		attrs = strings.TrimPrefix(attrs[end:], ",")
		switch name {
		case "METHOD":
			method = value
		case "URI":
			uri = value
		case "IV":
			h := strings.TrimPrefix(strings.ToLower(value), "0x")
			if len(h) == 0 || len(h) > 32 {
				return current, false, fmt.Errorf("无效 IV")
			}
			_, err := hex.Decode(current.iv[:], []byte(strings.Repeat("0", 32-len(h))+h))
			if err != nil {
				return current, false, err
			}
			hasIV = true
		}
	}
	if method == "NONE" {
		return current, hasIV, nil
	}
	if method != "AES-128" || uri == "" {
		return current, false, fmt.Errorf("不支持的 KEY 参数")
	}
	keyURL, err := base.Parse(uri)
	if err != nil {
		return current, false, err
	}
	var key bytes.Buffer
	if _, err = d.fetch(context.Background(), keyURL.String(), &key); err != nil {
		return current, false, fmt.Errorf("获取密钥失败：%w", err)
	}
	if key.Len() != 16 {
		return current, false, fmt.Errorf("AES-128 密钥长度错误")
	}
	current.block, err = aes.NewCipher(key.Bytes())
	if err != nil {
		return current, false, err
	}
	return current, hasIV, nil
}

// readSegment 返回的切片与 b 共用内存，调用方写完之前不能复用该缓冲区。
func (d *downloader) readSegment(ctx context.Context, s segment, b *bytes.Buffer) ([]byte, error) {
	if _, err := d.fetch(ctx, s.address, b); err != nil {
		return nil, err
	}
	data := b.Bytes()
	if s.block != nil {
		// CBC 只能处理完整的 AES 分组。先检查长度，再原地解密，省去一次整片复制。
		if len(data)%16 != 0 {
			return nil, fmt.Errorf("无效密文长度")
		}
		cipher.NewCBCDecrypter(s.block, s.iv[:]).CryptBlocks(data, data)
		// PKCS#7 最后一个字节给出填充长度，所有填充字节都应等于该长度。
		n := int(data[len(data)-1])
		if n == 0 || n > 16 || n >= len(data) || !bytes.Equal(data[len(data)-n:], bytes.Repeat([]byte{byte(n)}, n)) {
			return nil, fmt.Errorf("解密填充错误")
		}
		data = data[:len(data)-n]
	}
	// 兼容旧版行为，跳过第一个 TS 同步字节之前的前缀。单字节匹配不能验证整个 TS 流。
	if i := bytes.IndexByte(data, 0x47); i > 0 {
		data = data[i:]
	}
	return data, nil
}

// 每个任务独占一个缓冲区，写入后才分派下一项，限制乱序分片占用的内存。
type job struct {
	index int
	buf   bytes.Buffer
	data  []byte
	err   error
	done  chan struct{}
}

// download 先写临时文件，全部成功后再改名。即使中途失败，也保留之前的成品。
func (d *downloader) download(list []segment, path, id string) error {
	if !*mergedOnlyFlag {
		// 仅合并模式没有单独的 TS 文件，切换保存模式后需要使用独立的断点。
		id += ".keep"
		if err := os.MkdirAll(path, 0755); err != nil {
			return err
		}
	}
	part := path + "." + id + ".part"
	state := part + ".resume"

	out, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer out.Close()

	start, offset, err := resumeDownload(out, state, len(list))
	if err != nil {
		return err
	}
	if err = d.downloadInOrder(list, path, out, state, start, offset); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	// 所有分片写完且文件关闭成功后才替换目标。失败时保留临时文件供续传。
	if err = os.Rename(part, path+".mp4"); err != nil {
		return err
	}
	os.Remove(state)
	return nil
}

// resumeDownload 返回从第几个下标继续、从文件的第几个字节继续。
// 例如记录里是“64 102400”，就从第 65 片开始，前 102400 字节原样保留。
func resumeDownload(out *os.File, state string, total int) (int, int64, error) {
	var start int
	var offset int64
	info, err := out.Stat()
	if err != nil {
		return 0, 0, err
	}
	// 断点记录两个值：已完整写入的分片数、下次写入的字节偏移。
	// 断点缺失、损坏或超出临时文件长度时，从头下载。
	if raw, e := os.ReadFile(state); e == nil {
		_, e = fmt.Sscan(string(raw), &start, &offset)
		if e != nil || start < 0 || start > total || offset <= 0 || offset > info.Size() {
			start, offset = 0, 0
		}
	}
	// 中断前可能已写入断点之后的数据。先截掉未确认的尾部，再移动文件写指针。
	if err = out.Truncate(offset); err != nil {
		return 0, 0, err
	}
	if _, err = out.Seek(offset, 0); err != nil {
		return 0, 0, err
	}
	return start, offset, nil
}

// 先写临时记录再重命名，避免中断时留下只写了一半的断点。
func saveProgress(state string, count int, offset int64) error {
	if err := os.WriteFile(state+".tmp", []byte(fmt.Sprint(count, " ", offset)), 0600); err != nil {
		return err
	}
	return os.Rename(state+".tmp", state)
}

// worker 只负责取任务、下载和通知。谁先下完都行，写文件的顺序由下面的循环决定。
func (d *downloader) worker(ctx context.Context, queue <-chan *job, list []segment) {
	for j := range queue {
		if ctx.Err() != nil {
			return
		}
		j.data, j.err = d.readSegment(ctx, list[j.index], &j.buf)
		j.done <- struct{}{}
	}
}

// downloadInOrder 让多个协程同时下载，只有这里按清单顺序写文件。
func (d *downloader) downloadInOrder(list []segment, path string, out *os.File, state string, start int, offset int64) error {
	workers := *workersFlag
	if workers > len(list) {
		workers = len(list)
	}

	// 窗口最多容纳两批任务，允许后一批提前下载，同时限制等待写入的分片数。
	// 内存开销还取决于单个分片的大小，分片较大时可降低 -n。
	window := 2 * workers
	if window > len(list) {
		window = len(list)
	}
	queue := make(chan *job, window)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup

	// 退出时先取消在途请求，再关闭任务队列唤醒空闲协程，最后等待全部退出。
	defer func() {
		cancel()
		close(queue)
		wg.Wait()
	}()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.worker(ctx, queue, list)
		}()
	}

	// 例如同时下载 2 片，就先派出 4 个任务。第 1 片写完，才让第 5 片复用它的空间。
	slots := make([]job, window)
	for i := start; i < len(list) && i < start+window; i++ {
		j := &slots[i%window]
		j.index = i
		// 容量为 1，写入方提前退出时，工作协程仍能发送最后一次完成通知。
		j.done = make(chan struct{}, 1)
		queue <- j
	}

	fmt.Printf("共 %d 个分片  ·  并发 %d  ·  输出 %s.mp4\n", len(list), workers, path)
	progress := newProgress(start, len(list), offset)
	defer fmt.Println()

	// 比如第 2 片先到了，就让它等一等。写完第 1 片再取第 2 片。
	for i := start; i < len(list); i++ {
		j := &slots[i%window]
		<-j.done
		if j.err != nil {
			if i > start {
				if err := saveProgress(state, i, offset); err != nil {
					return err
				}
			}
			return fmt.Errorf("分片 %d: %w", i+1, j.err)
		}

		// -r=false 时额外留一份单独的 TS 文件。
		if !*mergedOnlyFlag {
			name := filepath.Join(path, fmt.Sprintf("%05d.ts", i+1))
			if err := os.WriteFile(name, j.data, 0644); err != nil {
				return err
			}
		}
		n, err := out.Write(j.data)
		if err != nil {
			return err
		}
		offset += int64(n)

		if i+window < len(list) {
			// 下一轮还用这个位置。写完再交回去，下载和写文件就不会同时改这块内存。
			j.index = i + window
			j.data = nil
			// 释放偶发超大分片的缓冲区，避免后续小分片长期占用大块内存。
			if j.buf.Cap() > 8<<20 {
				j.buf = bytes.Buffer{}
			}
			queue <- j
		}
		// 每 64 片保存一次进度，减少小文件写入。分片请求失败时额外保存一次。
		if (i+1)%64 == 0 {
			if err := saveProgress(state, i+1, offset); err != nil {
				return err
			}
		}
		progress.show(i+1, offset)
	}
	return nil
}

// progress 只由顺序写入协程更新，无需额外的锁。
// 百分比包含上次下载的分片，速度和预计剩余时间只使用本次运行的数据。
type progress struct {
	start, total int
	initialBytes int64
	began, last  time.Time
	width        int
}

func newProgress(start, total int, offset int64) *progress {
	p := &progress{start: start, total: total, initialBytes: offset, began: time.Now()}
	p.show(start, offset)
	return p
}

// show 用回车覆盖上一行。每秒最多刷新五次，最后一次始终显示完成进度。
func (p *progress) show(done int, offset int64) {
	now := time.Now()
	if done != p.total && now.Sub(p.last) < 200*time.Millisecond {
		return
	}
	p.last = now
	const cells = 16
	filled := int(int64(done) * cells / int64(p.total))
	bar := strings.Repeat("█", filled) + strings.Repeat("░", cells-filled)
	elapsed := now.Sub(p.began).Seconds()
	speed := 0.0
	remaining := "--:--"
	// 各片大小可能不同，按本次每片平均用时估算，未完成首片时不做预测。
	if done > p.start && elapsed > 0 {
		speed = float64(offset-p.initialBytes) / (1 << 20) / elapsed
		seconds := int(math.Ceil(elapsed * float64(p.total-done) / float64(done-p.start)))
		remaining = fmt.Sprintf("%02d:%02d", seconds/60, seconds%60)
	}
	if done == p.total {
		remaining = "00:00"
	}
	// 向下取整，避免最后一片尚未写入时就显示 100%。
	percent := int64(done) * 100 / int64(p.total)
	// 以已写入的明文长度估算成品大小，包含续传前的数据，避免把密文填充算进去。
	// 分片时长和码率会波动，未完成前标注“约”。首片写入前没有可靠样本。
	size := "共约 --"
	if done == p.total {
		size = "共 " + formatSize(float64(offset))
	} else if done > 0 {
		estimate := float64(offset) * float64(p.total) / float64(done)
		size = formatSize(float64(offset)) + " / 共约 " + formatSize(estimate)
	}
	line := fmt.Sprintf("[%s] %3d%% %d/%d  %s  %.2f MiB/s  剩余 %s", bar, percent, done, p.total, size, speed, remaining)
	// 最后一行去掉“约”和重复的大小，补空格清除旧行尾部。
	// 此处进度条宽度固定，中文每字占两列，其他可变字段均为 ASCII。
	width := len(line) - strings.Count(line, "约")
	pad := ""
	if width < p.width {
		pad = strings.Repeat(" ", p.width-width)
	}
	fmt.Print("\r", line, pad)
	p.width = width
}

// formatSize 按 1024 进位。例如 1024 MiB 显示为 1.00 GiB，与速度单位保持一致。
func formatSize(n float64) string {
	units := [...]string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", n)
	}
	return fmt.Sprintf("%.2f %s", n, units[i])
}

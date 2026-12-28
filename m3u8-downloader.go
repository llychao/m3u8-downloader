// @author:llychao<lychao_vip@163.com>
// @contributor: Junyi<me@junyi.pw>
// @date:2020-02-18
// @功能:golang m3u8 video Downloader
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
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// 命令行参数
	urlFlag = flag.String("u", "", "m3u8下载地址(http(s)://url/xx/xx/index.m3u8)")
	nFlag   = flag.Int("n", 24, "num:下载线程数(默认24)")
	htFlag  = flag.String("ht", "v1", "hostType:设置getHost的方式(v1: `http(s):// + url.Host + filepath.Dir(url.Path)`; v2: `http(s)://+ u.Host`")
	oFlag   = flag.String("o", "movie", "movieName:自定义文件名(默认为movie)不带后缀")
	cFlag   = flag.String("c", "", "cookie:自定义请求cookie")
	rFlag   = flag.Bool("r", true, "autoClear:是否自动清除ts文件")
	sFlag   = flag.Int("s", 0, "InsecureSkipVerify:是否允许不安全的请求(默认0)")
	spFlag  = flag.String("sp", "", "savePath:文件保存的绝对路径(默认为当前路径,建议默认值)")
)

type segment struct {
	address string
	block   cipher.Block
	iv      [16]byte
}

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
	fmt.Printf("\n[Success] 下载保存路径：%s.mp4 | 共耗时: %.3fs\n", filepath.Join(*spFlag, *oFlag), time.Since(start).Seconds())
}

func run() error {
	u, err := url.Parse(*urlFlag)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("请通过 -u 指定 HTTP(S) 播放列表")
	}
	if *nFlag < 1 || (*htFlag != "v1" && *htFlag != "v2") || *oFlag == "" || filepath.Base(*oFlag) != *oFlag || *oFlag == "." || *oFlag == ".." || filepath.IsAbs(*oFlag) {
		return fmt.Errorf("请检查 -n、-ht 和 -o 参数")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = *nFlag
	tr.MaxIdleConns = *nFlag
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: *sFlag != 0}
	defer tr.CloseIdleConnections()
	d := downloader{&http.Client{Transport: tr, Timeout: 60 * time.Second}, u.Scheme + "://" + u.Host}
	var body bytes.Buffer
	base, err := d.fetch(context.Background(), u.String(), &body)
	if err != nil {
		return err
	}
	if *htFlag == "v2" {
		base.Path = "/"
		base.RawPath = ""
	}
	list, err := d.parse(base, body.String())
	if err != nil {
		return err
	}
	path := filepath.Join(*spFlag, *oFlag)
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return d.download(list, path, fmt.Sprintf("%x", sha256.Sum256(append(body.Bytes(), base.String()...))))
}

func (d *downloader) fetch(ctx context.Context, address string, b *bytes.Buffer) (*url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; m3u8-downloader)")
	req.Header.Set("Referer", d.origin)
	if *cFlag != "" && req.URL.Scheme+"://"+req.URL.Host == d.origin {
		req.Header.Set("Cookie", *cFlag)
	}
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond << (attempt - 1)):
			}
		}
		var res *http.Response
		res, err = d.client.Do(req)
		if err != nil {
			continue
		}
		if res.StatusCode != 200 {
			res.Body.Close()
			err = fmt.Errorf("HTTP %s", res.Status)
			if res.StatusCode < 500 && res.StatusCode != 429 && res.StatusCode != 408 {
				break
			}
			continue
		}
		b.Reset()
		if res.ContentLength > 0 && res.ContentLength <= 8<<20 {
			b.Grow(int(res.ContentLength) + 512)
		}
		_, err = b.ReadFrom(res.Body)
		res.Body.Close()
		if err == nil && b.Len() > 0 {
			return res.Request.URL, nil
		}
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
	}
	return nil, err
}

func (d *downloader) parse(base *url.URL, body string) ([]segment, error) {
	var list []segment
	var seq uint64
	var current segment
	var explicit bool
	var err error
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"):
			seq, err = strconv.ParseUint(strings.TrimPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"), 10, 64)
			if err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "#EXT-X-KEY:"):
			current = segment{}
			explicit = false
			attrs := strings.TrimPrefix(line, "#EXT-X-KEY:")
			var uri, method string
			for len(attrs) > 0 {
				i := strings.IndexByte(attrs, '=')
				if i < 1 {
					return nil, fmt.Errorf("无效的 KEY 属性")
				}
				name := attrs[:i]
				attrs = attrs[i+1:]
				end := strings.IndexByte(attrs, ',')
				if strings.HasPrefix(attrs, "\"") {
					end = strings.IndexByte(attrs[1:], '"') + 2
					if end == 1 {
						return nil, fmt.Errorf("KEY 引号未闭合")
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
						return nil, fmt.Errorf("无效 IV")
					}
					_, err = hex.Decode(current.iv[:], []byte(strings.Repeat("0", 32-len(h))+h))
					if err != nil {
						return nil, err
					}
					explicit = true
				}
			}
			if method == "NONE" {
				continue
			}
			if method != "AES-128" || uri == "" {
				return nil, fmt.Errorf("不支持的 KEY 参数")
			}
			keyURL, err := base.Parse(uri)
			if err != nil {
				return nil, err
			}
			var key bytes.Buffer
			if _, err = d.fetch(context.Background(), keyURL.String(), &key); err != nil {
				return nil, err
			}
			if key.Len() != 16 {
				return nil, fmt.Errorf("AES-128 密钥长度错误")
			}
			current.block, err = aes.NewCipher(key.Bytes())
			if err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "#EXT-X-STREAM-INF:"), strings.HasPrefix(line, "#EXT-X-MAP:"), strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			return nil, fmt.Errorf("请使用独立 TS 分片的媒体播放列表")
		case line == "", strings.HasPrefix(line, "#"):
			continue
		default:
			u, err := base.Parse(line)
			if err != nil {
				return nil, err
			}
			current.address = u.String()
			if !explicit {
				binary.BigEndian.PutUint64(current.iv[8:], seq)
			}
			list = append(list, current)
			seq++
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("播放列表为空")
	}
	return list, nil
}

func (d *downloader) read(ctx context.Context, s segment, b *bytes.Buffer) ([]byte, error) {
	if _, err := d.fetch(ctx, s.address, b); err != nil {
		return nil, err
	}
	data := b.Bytes()
	if s.block != nil {
		if len(data)%16 != 0 {
			return nil, fmt.Errorf("无效密文长度")
		}
		cipher.NewCBCDecrypter(s.block, s.iv[:]).CryptBlocks(data, data)
		n := int(data[len(data)-1])
		if n == 0 || n > 16 || n >= len(data) || !bytes.Equal(data[len(data)-n:], bytes.Repeat([]byte{byte(n)}, n)) {
			return nil, fmt.Errorf("解密填充错误")
		}
		data = data[:len(data)-n]
	}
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

func (d *downloader) download(list []segment, path, id string) error {
	if !*rFlag {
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
	var start int
	var offset int64
	info, err := out.Stat()
	if err != nil {
		return err
	}
	if raw, e := os.ReadFile(state); e == nil {
		if _, e = fmt.Sscan(string(raw), &start, &offset); e != nil || start < 0 || start > len(list) || offset <= 0 || offset > info.Size() {
			start, offset = 0, 0
		}
	}
	if err = out.Truncate(offset); err != nil {
		return err
	}
	if _, err = out.Seek(offset, 0); err != nil {
		return err
	}
	workers := *nFlag
	if workers > len(list) {
		workers = len(list)
	}
	window := 2 * workers
	if window > len(list) {
		window = len(list)
	}
	queue := make(chan *job, window)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() { cancel(); close(queue); wg.Wait() }()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range queue {
				if ctx.Err() != nil {
					return
				}
				j.data, j.err = d.read(ctx, list[j.index], &j.buf)
				j.done <- struct{}{}
			}
		}()
	}
	slots := make([]job, window)
	for i := start; i < len(list) && i < start+window; i++ {
		j := &slots[i%window]
		j.index = i
		j.done = make(chan struct{}, 1)
		queue <- j
	}
	var last time.Time
	checkpoint := func(count int) error {
		if err := os.WriteFile(state+".tmp", []byte(fmt.Sprint(count, " ", offset)), 0600); err != nil {
			return err
		}
		return os.Rename(state+".tmp", state)
	}
	for i := start; i < len(list); i++ {
		j := &slots[i%window]
		<-j.done
		if j.err != nil {
			if i > start {
				if err = checkpoint(i); err != nil {
					return err
				}
			}
			return fmt.Errorf("分片 %d: %w", i+1, j.err)
		}
		if !*rFlag {
			name := filepath.Join(path, fmt.Sprintf("%05d.ts", i+1))
			if err = os.WriteFile(name, j.data, 0644); err != nil {
				return err
			}
		}
		n, err := out.Write(j.data)
		if err != nil {
			return err
		}
		offset += int64(n)
		if i+window < len(list) {
			j.index = i + window
			j.data = nil
			if j.buf.Cap() > 8<<20 {
				j.buf = bytes.Buffer{}
			}
			queue <- j
		}
		if (i+1)%64 == 0 {
			if err = checkpoint(i + 1); err != nil {
				return err
			}
		}
		if time.Since(last) > 200*time.Millisecond || i+1 == len(list) {
			fmt.Printf("\r下载中 %d/%d", i+1, len(list))
			last = time.Now()
		}
	}
	if err = out.Close(); err != nil {
		return err
	}
	if err = os.Rename(part, path+".mp4"); err != nil {
		return err
	}
	os.Remove(state)
	return nil
}

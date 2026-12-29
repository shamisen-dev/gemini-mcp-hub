package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	autoCompressEnabled atomic.Bool
	autoCompressQuality atomic.Int32
)

func init() {
	autoCompressEnabled.Store(true)
	autoCompressQuality.Store(82)
}

// SetCompressionConfig updates the runtime media compression policy used by InspectImage*.
func SetCompressionConfig(enabled bool, quality int) {
	autoCompressEnabled.Store(enabled)
	if quality < 30 {
		quality = 30
	}
	if quality > 95 {
		quality = 95
	}
	autoCompressQuality.Store(int32(quality))
}

type ImageInspection struct {
	Base64   string
	MIME     string
	OrigW    int
	OrigH    int
	OutW     int
	OutH     int
	ByteSize int
	Audit    *VisualAudit
}

type VideoMeta struct {
	DurationSec float64
	DurationStr string
	Resolution  string
	Width       int
	Height      int
	VideoCodec  string
	AudioCodec  string
	FrameTimes  []float64
	FFmpegFound bool
}

// InspectImage decodes a local image, resizes to maxWidth if larger, and encodes a compact
// MCP-ready base64 payload so Gemini can visually inspect it.
func InspectImage(ctx context.Context, path string, maxWidth int) (*ImageInspection, error) {
	return InspectImageWithOptions(ctx, path, maxWidth, true, 40)
}

func InspectImageWithOptions(ctx context.Context, path string, maxWidth int, includeAudit bool, maxOCRLines int) (*ImageInspection, error) {
	if maxWidth <= 0 {
		maxWidth = 1400
	}
	if maxWidth > 2000 {
		maxWidth = 2000
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(filepath.Ext(path))

	// Decode natively (PNG/JPEG/GIF)
	img, format, decErr := image.Decode(bytes.NewReader(raw))
	if decErr != nil {
		// Fallback: convert webp/bmp via ffmpeg if installed
		if ff := FindFFmpeg(); ff != "" {
			if converted, err := ffmpegConvertImage(ctx, ff, path); err == nil {
				img, format, decErr = image.Decode(bytes.NewReader(converted))
				if decErr == nil {
					raw = converted
				}
			}
		}
		if decErr != nil {
			// Last resort: if webp and <= 1.5MB, pass raw webp directly
			if ext == ".webp" && len(raw) <= 1500*1024 {
				return &ImageInspection{
					Base64:   base64.StdEncoding.EncodeToString(raw),
					MIME:     "image/webp",
					ByteSize: len(raw),
				}, nil
			}
			return nil, fmt.Errorf("failed to decode image %s: %w", filepath.Base(path), decErr)
		}
	}

	bounds := img.Bounds()
	origW, origH := bounds.Dx(), bounds.Dy()
	outImg := img
	outW, outH := origW, origH
	if origW > maxWidth && origW > 0 {
		outW = maxWidth
		outH = int(math.Round(float64(origH) * float64(maxWidth) / float64(origW)))
		if outH < 1 {
			outH = 1
		}
		outImg = resizeBilinear(img, outW, outH)
	}

	// Encode compactly when autoCompressEnabled is true, honoring autoCompressQuality.
	var buf bytes.Buffer
	mimeType := "image/jpeg"
	compressOn := autoCompressEnabled.Load()
	q := int(autoCompressQuality.Load())
	if q < 30 || q > 95 {
		q = 82
	}
	if !compressOn {
		outMIME := "image/png"
		switch format {
		case "jpeg":
			outMIME = "image/jpeg"
		case "gif":
			outMIME = "image/gif"
		}
		var audit *VisualAudit
		if includeAudit {
			audit = RunImageAuditWithLimit(ctx, path, img, maxOCRLines)
		}
		if outW == origW && outH == origH {
			return &ImageInspection{
				Base64:   base64.StdEncoding.EncodeToString(raw),
				MIME:     outMIME,
				OrigW:    origW,
				OrigH:    origH,
				OutW:     outW,
				OutH:     outH,
				ByteSize: len(raw),
				Audit:    audit,
			}, nil
		}
		if format == "jpeg" {
			_ = jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: 95})
			mimeType = "image/jpeg"
		} else if err := png.Encode(&buf, outImg); err == nil {
			mimeType = "image/png"
		} else {
			buf.Reset()
		}
	} else if format == "png" && outW*outH <= 1400*1100 {
		if err := png.Encode(&buf, outImg); err == nil && buf.Len() <= 650*1024 {
			mimeType = "image/png"
		} else {
			buf.Reset()
		}
	}
	if buf.Len() == 0 {
		mimeType = "image/jpeg"
		_ = jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: q})
		if compressOn && buf.Len() > 950*1024 {
			fallbackQ := q - 15
			if fallbackQ < 30 {
				fallbackQ = 30
			}
			buf.Reset()
			_ = jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: fallbackQ})
		}
	}

	var audit *VisualAudit
	if includeAudit {
		audit = RunImageAuditWithLimit(ctx, path, img, maxOCRLines)
	}
	return &ImageInspection{
		Base64:   base64.StdEncoding.EncodeToString(buf.Bytes()),
		MIME:     mimeType,
		OrigW:    origW,
		OrigH:    origH,
		OutW:     outW,
		OutH:     outH,
		ByteSize: buf.Len(),
		Audit:    audit,
	}, nil
}

// CompressImageBytes compresses raw image bytes (PNG/JPEG/GIF) according to the
// runtime AutoCompressMedia / MediaCompressQuality settings. When disabled, it
// returns the original bytes and MIME type unchanged.
func CompressImageBytes(raw []byte, origMIME string) ([]byte, string) {
	if len(raw) == 0 || !autoCompressEnabled.Load() {
		return raw, origMIME
	}
	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return raw, origMIME
	}
	if format == "gif" {
		return raw, "image/gif"
	}
	bounds := img.Bounds()
	origW, origH := bounds.Dx(), bounds.Dy()
	w, h := origW, origH
	outImg := img
	if w > 1400 {
		nw := 1400
		nh := int(math.Round(float64(h) * float64(nw) / float64(w)))
		if nh < 1 {
			nh = 1
		}
		outImg = resizeBilinear(img, nw, nh)
		w, h = nw, nh
	}
	q := int(autoCompressQuality.Load())
	if q < 30 || q > 95 {
		q = 82
	}
	var buf bytes.Buffer
	mimeType := "image/jpeg"
	if format == "png" && w == origW && h == origH && origW*origH <= 1400*1100 && len(raw) <= 650*1024 {
		return raw, "image/png"
	}
	if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: q}); err != nil {
		return raw, origMIME
	}
	if buf.Len() > 950*1024 {
		fallbackQ := q - 15
		if fallbackQ < 30 {
			fallbackQ = 30
		}
		buf.Reset()
		if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: fallbackQ}); err != nil {
			return raw, origMIME
		}
	}
	if buf.Len() >= len(raw) && origMIME != "" {
		return raw, origMIME
	}
	return buf.Bytes(), mimeType
}

// CompressImageBase64 compresses a base64-encoded image string according to the
// runtime AutoCompressMedia / MediaCompressQuality settings.
func CompressImageBase64(rawB64, origMIME string) (string, string) {
	if rawB64 == "" || !autoCompressEnabled.Load() {
		return rawB64, origMIME
	}
	raw, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		return rawB64, origMIME
	}
	outBytes, outMIME := CompressImageBytes(raw, origMIME)
	if len(outBytes) == len(raw) && outMIME == origMIME {
		return rawB64, origMIME
	}
	return base64.StdEncoding.EncodeToString(outBytes), outMIME
}

// InspectVideo probes a local video using ffmpeg and builds a multi-frame timestamped
// storyboard contact-sheet JPEG so Gemini can visually inspect the entire video in one call.
func InspectVideo(ctx context.Context, path string, numFrames int, timestamps []float64) (*ImageInspection, *VideoMeta, error) {
	return InspectVideoWithOptions(ctx, path, numFrames, timestamps, true, 40)
}

func InspectVideoWithOptions(ctx context.Context, path string, numFrames int, timestamps []float64, includeAudit bool, maxOCRLines int) (*ImageInspection, *VideoMeta, error) {
	meta := &VideoMeta{}
	ff := FindFFmpeg()
	if ff == "" {
		return nil, meta, fmt.Errorf("ffmpeg not found on system (preview URL still works)")
	}
	meta.FFmpegFound = true

	// 1. Probe metadata via ffmpeg -i
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ff, "-hide_banner", "-i", path)
	hideCmdWindow(cmd)
	out, _ := cmd.CombinedOutput()
	parseFFmpegProbe(string(out), meta)

	// 2. Decide sample timestamps
	if numFrames <= 0 {
		numFrames = 6
	}
	if numFrames > 9 {
		numFrames = 9
	}
	times := make([]float64, 0, numFrames)
	if len(timestamps) > 0 {
		for _, t := range timestamps {
			if t < 0 {
				t = 0
			}
			if meta.DurationSec > 0.5 && t > meta.DurationSec-0.2 {
				t = meta.DurationSec - 0.2
			}
			times = append(times, t)
			if len(times) >= 9 {
				break
			}
		}
	} else {
		dur := meta.DurationSec
		if dur <= 0.5 {
			times = []float64{0}
		} else if numFrames == 1 {
			times = []float64{dur * 0.5}
		} else {
			startFrac, endFrac := 0.04, 0.96
			for i := 0; i < numFrames; i++ {
				frac := startFrac + (endFrac-startFrac)*float64(i)/float64(numFrames-1)
				times = append(times, dur*frac)
			}
		}
	}
	meta.FrameTimes = times

	// 3. Extract frames concurrently into a temp dir
	tmpDir, err := os.MkdirTemp("", "gmh-vframes-*")
	if err != nil {
		return nil, meta, err
	}
	defer os.RemoveAll(tmpDir)

	type extracted struct {
		idx  int
		ts   float64
		path string
		img  image.Image
	}
	results := make([]extracted, len(times))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for i, ts := range times {
		wg.Add(1)
		go func(idx int, sec float64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			framePath := filepath.Join(tmpDir, fmt.Sprintf("f_%02d.jpg", idx))
			fCtx, fCancel := context.WithTimeout(ctx, 12*time.Second)
			defer fCancel()
			c := exec.CommandContext(fCtx, ff, "-hide_banner", "-loglevel", "error", "-y",
				"-ss", fmt.Sprintf("%.2f", sec),
				"-i", path,
				"-frames:v", "1",
				"-q:v", "2",
				framePath,
			)
			hideCmdWindow(c)
			if err := c.Run(); err != nil {
				return
			}
			if f, err := os.Open(framePath); err == nil {
				defer f.Close()
				if im, _, err := image.Decode(f); err == nil {
					results[idx] = extracted{idx: idx, ts: sec, path: framePath, img: im}
				}
			}
		}(i, ts)
	}
	wg.Wait()

	var valid []extracted
	var validPaths []string
	var validTimes []float64
	var validImgs []image.Image
	for _, r := range results {
		if r.img != nil {
			valid = append(valid, r)
			validPaths = append(validPaths, r.path)
			validTimes = append(validTimes, r.ts)
			validImgs = append(validImgs, r.img)
		}
	}
	if len(valid) == 0 {
		return nil, meta, fmt.Errorf("failed to extract any video frames")
	}

	// Run pixel + WinRT OCR visual audit across all extracted frames in one batch
	var audit *VisualAudit
	if includeAudit {
		audit = RunVideoFramesAuditWithLimit(ctx, validPaths, validTimes, validImgs, maxOCRLines)
	}

	// 4. Composite clean grid contact-sheet purely in Go with timestamp badges
	cols := 3
	if len(valid) <= 2 {
		cols = len(valid)
	} else if len(valid) <= 4 {
		cols = 2
	}
	rows := (len(valid) + cols - 1) / cols
	rawW := valid[0].img.Bounds().Dx()
	rawH := valid[0].img.Bounds().Dy()
	cellW := 520
	if rawW < cellW {
		cellW = rawW
	}
	cellH := int(math.Round(float64(rawH) * float64(cellW) / float64(maxInt(1, rawW))))
	gap := 14
	pad := 16
	sheetW := pad*2 + cols*cellW + (cols-1)*gap
	sheetH := pad*2 + rows*cellH + (rows-1)*gap

	canvas := image.NewRGBA(image.Rect(0, 0, sheetW, sheetH))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.RGBA{14, 18, 30, 255}}, image.Point{}, draw.Src)

	for i, item := range valid {
		r := i / cols
		c := i % cols
		x0 := pad + c*(cellW+gap)
		y0 := pad + r*(cellH+gap)
		im := item.img
		if im.Bounds().Dx() != cellW || im.Bounds().Dy() != cellH {
			im = resizeBilinear(im, cellW, cellH)
		}
		draw.Draw(canvas, image.Rect(x0, y0, x0+cellW, y0+cellH), im, im.Bounds().Min, draw.Src)
		drawTimestampBadge(canvas, x0+10, y0+10, formatTimeShort(item.ts))
	}

	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 84})
	if buf.Len() > 950*1024 {
		buf.Reset()
		_ = jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: 70})
	}

	return &ImageInspection{
		Base64:   base64.StdEncoding.EncodeToString(buf.Bytes()),
		MIME:     "image/jpeg",
		OrigW:    meta.Width,
		OrigH:    meta.Height,
		OutW:     sheetW,
		OutH:     sheetH,
		ByteSize: buf.Len(),
		Audit:    audit,
	}, meta, nil
}

var (
	ffmpegOnce sync.Once
	ffmpegPath string
)

func FindFFmpeg() string {
	ffmpegOnce.Do(func() {
		if p, err := exec.LookPath("ffmpeg"); err == nil {
			ffmpegPath = p
			return
		}
		// Fallback: check Python's imageio_ffmpeg if installed
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "python", "-c", "import imageio_ffmpeg; print(imageio_ffmpeg.get_ffmpeg_exe())")
		hideCmdWindow(cmd)
		if out, err := cmd.Output(); err == nil {
			cand := strings.TrimSpace(string(out))
			if cand != "" {
				if _, err := os.Stat(cand); err == nil {
					ffmpegPath = cand
					return
				}
			}
		}
	})
	return ffmpegPath
}

func ffmpegConvertImage(ctx context.Context, ff, path string) ([]byte, error) {
	cCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cCtx, ff, "-hide_banner", "-loglevel", "error", "-i", path, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "mjpeg", "-")
	hideCmdWindow(cmd)
	return cmd.Output()
}

var (
	reDur   = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+(?:\.\d+)?)`)
	reVideo = regexp.MustCompile(`Video:\s*([a-zA-Z0-9_]+).*?(\d{2,5})x(\d{2,5})`)
	reAudio = regexp.MustCompile(`Audio:\s*([a-zA-Z0-9_]+)`)
)

func parseFFmpegProbe(stderr string, meta *VideoMeta) {
	if m := reDur.FindStringSubmatch(stderr); len(m) == 4 {
		h, _ := strconv.Atoi(m[1])
		mn, _ := strconv.Atoi(m[2])
		sec, _ := strconv.ParseFloat(m[3], 64)
		meta.DurationSec = float64(h*3600+mn*60) + sec
		if h > 0 {
			meta.DurationStr = fmt.Sprintf("%02d:%02d:%02d", h, mn, int(sec))
		} else {
			meta.DurationStr = fmt.Sprintf("%02d:%02d", mn, int(sec))
		}
	}
	if m := reVideo.FindStringSubmatch(stderr); len(m) == 4 {
		meta.VideoCodec = m[1]
		meta.Width, _ = strconv.Atoi(m[2])
		meta.Height, _ = strconv.Atoi(m[3])
		meta.Resolution = fmt.Sprintf("%dx%d", meta.Width, meta.Height)
	}
	if m := reAudio.FindStringSubmatch(stderr); len(m) == 2 {
		meta.AudioCodec = m[1]
	}
}

func formatTimeShort(sec float64) string {
	s := int(math.Round(sec))
	if s < 0 {
		s = 0
	}
	m := s / 60
	r := s % 60
	return fmt.Sprintf("%02d:%02d", m, r)
}

func resizeBilinear(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}
	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)

	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		fy := sy - float64(y0)
		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			fx := sx - float64(x0)

			r00, g00, b00, a00 := src.At(sb.Min.X+x0, sb.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := src.At(sb.Min.X+x1, sb.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := src.At(sb.Min.X+x0, sb.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := src.At(sb.Min.X+x1, sb.Min.Y+y1).RGBA()

			blend := func(c00, c10, c01, c11 uint32) uint8 {
				top := float64(c00)*(1-fx) + float64(c10)*fx
				bot := float64(c01)*(1-fx) + float64(c11)*fx
				v := (top*(1-fy) + bot*fy) / 257.0
				if v < 0 {
					return 0
				}
				if v > 255 {
					return 255
				}
				return uint8(v + 0.5)
			}
			off := dst.PixOffset(x, y)
			dst.Pix[off+0] = blend(r00, r10, r01, r11)
			dst.Pix[off+1] = blend(g00, g10, g01, g11)
			dst.Pix[off+2] = blend(b00, b10, b01, b11)
			dst.Pix[off+3] = blend(a00, a10, a01, a11)
		}
	}
	return dst
}

// Tiny 5x7 pixel font for crisp timestamp badges on video storyboards (zero external fonts).
var digitFont = map[rune][7]string{
	'0': {"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	'1': {"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	'2': {"01110", "10001", "00001", "00110", "01000", "10000", "11111"},
	'3': {"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	'4': {"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	'5': {"11111", "10000", "11110", "00001", "00001", "10001", "01110"},
	'6': {"01110", "10000", "11110", "10001", "10001", "10001", "01110"},
	'7': {"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	'8': {"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	'9': {"01110", "10001", "10001", "01111", "00001", "00010", "01100"},
	':': {"00000", "00100", "00100", "00000", "00100", "00100", "00000"},
}

func drawTimestampBadge(dst *image.RGBA, x0, y0 int, label string) {
	scale := 2
	charW := 6 * scale
	padX, padY := 10, 6
	bw := padX*2 + len(label)*charW - scale
	bh := padY*2 + 7*scale

	// Dark translucent pill
	for y := y0; y < y0+bh && y < dst.Bounds().Max.Y; y++ {
		for x := x0; x < x0+bw && x < dst.Bounds().Max.X; x++ {
			cur := dst.RGBAAt(x, y)
			dst.SetRGBA(x, y, color.RGBA{
				R: uint8((int(cur.R)*30 + 12*70) / 100),
				G: uint8((int(cur.G)*30 + 18*70) / 100),
				B: uint8((int(cur.B)*30 + 34*70) / 100),
				A: 255,
			})
		}
	}

	cx := x0 + padX
	cy := y0 + padY
	fg := color.RGBA{248, 250, 252, 255}
	for _, ch := range label {
		glyph, ok := digitFont[ch]
		if ok {
			for row := 0; row < 7; row++ {
				for col := 0; col < 5; col++ {
					if glyph[row][col] == '1' {
						for dy := 0; dy < scale; dy++ {
							for dx := 0; dx < scale; dx++ {
								dst.SetRGBA(cx+col*scale+dx, cy+row*scale+dy, fg)
							}
						}
					}
				}
			}
		}
		cx += charW
	}
}

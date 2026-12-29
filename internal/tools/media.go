package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"gemini-mcp-hub/internal/mcp"
	"gemini-mcp-hub/internal/media"
)

func (b *Bundle) registerMediaTools(s *mcp.Server) {
	s.Register(&mcp.ToolDef{
		Name:        "preview_media",
		Description: "Visually inspect a local image or video (extracting a timestamped multi-frame storyboard for videos so you can inspect visual quality, layout, subtitles, and privacy before delivering) AND publish a 1-click Preview Page URL (HTTPS + Local 127.0.0.1) + ready-to-paste Markdown link so the user can view images or play videos directly from Gemini's answer in one click.",
		InputSchema: schemaObj(map[string]any{
			"path":      schemaStr("Path to a local image (.png/.jpg/.webp/.gif), video (.mp4/.webm/.mov/.mkv), audio, PDF, or HTML file"),
			"title":     schemaStr("Optional display title for the preview card"),
			"max_width": schemaInt("Max width in pixels for image visual inspection (default 1400, max 2000)"),
			"frames":    schemaInt("For videos: number of evenly-spaced storyboard frames to extract for visual self-check (default 6, max 9)"),
			"timestamps": map[string]any{
				"type":        "array",
				"description": "For videos: optional exact timestamps in seconds to inspect closely (e.g. [2, 15, 36, 43])",
				"items":       map[string]any{"type": "number"},
			},
			"open_now":      schemaBool("If true, also immediately open the preview page in the user's local desktop browser (default false)"),
			"include_audit": schemaBool("Run local pixel + offline WinRT OCR visual_audit (default true; set false for instant link-only publish)"),
			"max_ocr_lines": schemaInt("Max OCR text lines returned per frame in visual_audit (default 40, max 120)"),
		}, []string{"path"}),
		Annotations: readOnlyAnnot("检查并预览本地图片/视频/媒体"),
		Handler:     b.handlePreviewMedia,
	})
}

func (b *Bundle) handlePreviewMedia(ctx context.Context, args map[string]any) (*mcp.ToolResult, error) {
	rawPath := strArg(args, "path", "")
	resolved, err := b.guard.ResolvePath(rawPath, false)
	if err != nil {
		return nil, err
	}
	title := strArg(args, "title", "")
	maxWidth := intArg(args, "max_width", 1400)
	frames := intArg(args, "frames", 6)
	openNow := boolArg(args, "open_now", false)
	includeAudit := boolArg(args, "include_audit", true)
	maxOCRLines := intArg(args, "max_ocr_lines", 40)

	var timestamps []float64
	if rawTS, ok := args["timestamps"].([]any); ok {
		for _, v := range rawTS {
			switch n := v.(type) {
			case float64:
				timestamps = append(timestamps, n)
			case int:
				timestamps = append(timestamps, float64(n))
			}
		}
	}

	return b.inspectAndPublishMedia(ctx, resolved, title, maxWidth, frames, timestamps, openNow, includeAudit, maxOCRLines)
}

func (b *Bundle) inspectAndPublishMedia(
	ctx context.Context,
	resolvedPath string,
	title string,
	maxWidth int,
	numFrames int,
	timestamps []float64,
	openNow bool,
	includeAudit bool,
	maxOCRLines int,
) (*mcp.ToolResult, error) {
	kind, mimeType := media.DetectKindAndMIME(resolvedPath)

	var (
		insp     *media.ImageInspection
		vmeta    *media.VideoMeta
		inspErr  error
		width    int
		height   int
		duration string
	)

	switch kind {
	case "image":
		insp, inspErr = media.InspectImageWithOptions(ctx, resolvedPath, maxWidth, includeAudit, maxOCRLines)
		if insp != nil {
			width, height = insp.OrigW, insp.OrigH
		}
	case "video":
		insp, vmeta, inspErr = media.InspectVideoWithOptions(ctx, resolvedPath, numFrames, timestamps, includeAudit, maxOCRLines)
		if vmeta != nil {
			width, height = vmeta.Width, vmeta.Height
			duration = vmeta.DurationStr
		}
	}

	var (
		item *media.Item
		urls media.URLs
	)
	if b.media != nil {
		var regErr error
		item, regErr = b.media.Register(resolvedPath, title, width, height, duration)
		if regErr != nil {
			return nil, regErr
		}
		urls = b.media.BuildURLs(item)
		if openNow {
			_ = media.OpenLocalFile(urls.LocalView, false)
		}
	}

	displayTitle := title
	if displayTitle == "" && item != nil {
		displayTitle = item.Title
	}

	primaryView := urls.PublicView
	if primaryView == "" {
		primaryView = urls.LocalView
	}
	primaryRaw := urls.PublicRaw
	if primaryRaw == "" {
		primaryRaw = urls.LocalRaw
	}

	var mdPreview string
	switch kind {
	case "image":
		var links []string
		if urls.PublicView != "" {
			links = append(links, fmt.Sprintf("[高清预览大图：%s](%s)", displayTitle, urls.PublicView))
		}
		if urls.LocalView != "" {
			links = append(links, fmt.Sprintf("[本机打开 / 定位文件夹](%s)", urls.LocalView))
		}
		mdPreview = strings.Join(links, " · ")
	case "video":
		var links []string
		if urls.PublicView != "" {
			links = append(links, fmt.Sprintf("[▶ 点击在线播放：%s](%s)", displayTitle, urls.PublicView))
		}
		if urls.LocalView != "" {
			links = append(links, fmt.Sprintf("[本机极速播放 / 定位文件夹](%s)", urls.LocalView))
		}
		mdPreview = strings.Join(links, " · ")
	default:
		var links []string
		if urls.PublicView != "" {
			links = append(links, fmt.Sprintf("[点击在线预览：%s](%s)", displayTitle, urls.PublicView))
		}
		if urls.LocalView != "" {
			links = append(links, fmt.Sprintf("[本机打开](%s)", urls.LocalView))
		}
		mdPreview = strings.Join(links, " · ")
	}

	payload := map[string]any{
		"ok":                true,
		"path":              resolvedPath,
		"kind":              kind,
		"mime":              mimeType,
		"preview_url":       primaryView,
		"raw_url":           primaryRaw,
		"local_preview_url": urls.LocalView,
		"markdown_preview":  mdPreview,
		"reply_instruction": "Include markdown_preview directly in your answer to the user so they can preview or play the file in 1 click. Visually check the attached image/storyboard for any defects (ghosting, clipping, overlap, or personal data leaks) before finishing.",
	}
	if item != nil {
		payload["size_bytes"] = item.Size
		payload["token"] = item.Token
	}
	if width > 0 && height > 0 {
		payload["resolution"] = fmt.Sprintf("%dx%d", width, height)
	}
	if vmeta != nil {
		payload["video"] = map[string]any{
			"duration":         vmeta.DurationStr,
			"duration_sec":     vmeta.DurationSec,
			"video_codec":      vmeta.VideoCodec,
			"audio_codec":      vmeta.AudioCodec,
			"sampled_seconds":  vmeta.FrameTimes,
			"storyboard_ready": insp != nil,
		}
	}
	if insp != nil {
		payload["visual_inspection"] = map[string]any{
			"attached":   true,
			"image_mime": insp.MIME,
			"image_size": fmt.Sprintf("%dx%d", insp.OutW, insp.OutH),
			"kb":         insp.ByteSize / 1024,
		}
		if insp.Audit != nil {
			payload["visual_audit"] = insp.Audit
		}
		cfg := b.cfgMgr.Get()
		if review, vErr := media.ReviewWithVisionAPI(ctx, cfg.VisionAPIKey, cfg.VisionModel, kind, insp.Base64, insp.MIME); review != "" {
			payload["ai_vision_review"] = review
		} else if vErr != nil {
			payload["ai_vision_error"] = vErr.Error()
		}
	} else if inspErr != nil {
		payload["visual_inspection"] = map[string]any{
			"attached": false,
			"note":     inspErr.Error(),
		}
	}

	rawJSON, _ := json.MarshalIndent(payload, "", "  ")
	content := []mcp.ContentItem{
		{Type: "text", Text: string(rawJSON)},
	}
	if insp != nil && insp.Base64 != "" {
		content = append(content, mcp.ContentItem{
			Type:     "image",
			Data:     insp.Base64,
			MimeType: insp.MIME,
		})
	}
	return &mcp.ToolResult{Content: content}, nil
}

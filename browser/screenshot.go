package browser

import (
	"context"
	"encoding/base64"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

// maxScreenshot leaves room in one device message for the JSON around the image.
const maxScreenshot = devicewire.MaxPayloadBytes - 4<<10

func (t *tab) screenshot(ctx context.Context) (*mcp.ImageContent, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	quality := int64(80)
	params := page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatJpeg, Quality: &quality}
	for scale := 0.5; ; scale /= 2 {
		shot, err := chromedp.Call(ctx, page.CaptureScreenshot, params)
		if err != nil {
			return nil, browserError("Could not capture the page. Reload it and try again")
		}
		if base64.StdEncoding.EncodedLen(len(shot.Data)) <= maxScreenshot {
			return &mcp.ImageContent{Data: shot.Data, MIMEType: "image/jpeg"}, nil
		}
		m, err := chromedp.Call(ctx, page.GetLayoutMetrics, cdp.Empty{})
		if err != nil {
			return nil, err
		}
		v := m.CSSVisualViewport
		params.Clip = &page.Viewport{X: v.PageX, Y: v.PageY, Width: v.ClientWidth, Height: v.ClientHeight, Scale: scale}
	}
}

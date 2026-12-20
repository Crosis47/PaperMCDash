package main

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
)

const maxImageEncoded = 4 << 20

// The browser re-encodes the pasted bitmap as JPEG, stripping metadata.
// Only accept inline image bytes, never a URL supplied by a chat client.
func validChatImage(data string) bool {
	if len(data) > maxImageEncoded {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 2048 || cfg.Height > 2048 {
		return false
	}
	_, err = jpeg.Decode(bytes.NewReader(raw))
	return err == nil
}

// Keep history text-only. Only the last user turn can carry an image.
func providerMessages(format string, messages []aiMessage, screenshot string) any {
	if screenshot == "" {
		return messages
	}
	turns := make([]any, len(messages))
	for i, m := range messages {
		turns[i] = m
	}
	last := messages[len(messages)-1]
	text := map[string]string{"type": "text", "text": last.Content}
	image := map[string]any{"type": "image_url"}
	switch format {
	case "responses":
		text["type"] = "input_text"
		image["type"] = "input_image"
		image["image_url"] = "data:image/jpeg;base64," + screenshot
	case "messages":
		image["type"] = "image"
		image["source"] = map[string]string{"type": "base64", "media_type": "image/jpeg", "data": screenshot}
	default:
		image["image_url"] = map[string]string{"url": "data:image/jpeg;base64," + screenshot}
	}
	turns[len(turns)-1] = map[string]any{"role": last.Role, "content": []any{text, image}}
	return turns
}

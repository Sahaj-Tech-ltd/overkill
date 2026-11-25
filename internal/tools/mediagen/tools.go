package mediagen

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

// VideoTool implements generate_video.
type VideoTool struct{ c *client }

// NewVideoTool builds generate_video from [media_gen] config. Relative
// image_path values resolve against root (the session workspace).
func NewVideoTool(cfg config.MediaGenConfig, root string) *VideoTool {
	c := newClient(cfg)
	c.root = root
	return &VideoTool{c: c}
}

func (t *VideoTool) Name() string { return "generate_video" }

func (t *VideoTool) Description() string {
	return "Generate a video clip from a text prompt (or animate a start image with image_path) using fal.ai, wait for it to finish and save it locally. Returns the saved file path and the source URL. Needs [media_gen] fal_key or FAL_KEY; models are set in [media_gen]. Paid API: each call costs money."
}

func (t *VideoTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"prompt":{"type":"string","minLength":1,"maxLength":8192,"description":"What the video shows."},` +
		`"duration_seconds":{"type":"integer","minimum":1,"maximum":60,"description":"Clip length; the model may only accept certain values (Kling: 3-15). Model default when omitted."},` +
		`"aspect_ratio":{"type":"string","enum":["16:9","9:16","1:1","4:3","3:4","21:9"],"description":"Text-to-video only."},` +
		`"image_path":{"type":"string","maxLength":4096,"description":"Start frame for image-to-video: a local .png/.jpg/.webp/.gif or an https URL."}` +
		`},"required":["prompt"],"additionalProperties":false}`)
}

type videoInput struct {
	Prompt      string `json:"prompt"`
	Duration    int    `json:"duration_seconds"`
	AspectRatio string `json:"aspect_ratio"`
	ImagePath   string `json:"image_path"`
}

func (t *VideoTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	const tool = "generate_video"
	var in videoInput
	if err := decodeStrict(tool, input, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, fmt.Errorf("%s: prompt is required", tool)
	}
	if len(in.Prompt) > maxPromptLen || len(in.AspectRatio) > 16 || len(in.ImagePath) > 4096 || in.Duration < 0 || in.Duration > 60 {
		return nil, fmt.Errorf("%s: input field exceeds bound", tool)
	}
	cfg := t.c.cfg
	payload := map[string]any{"prompt": in.Prompt}
	model := orDefault(cfg.VideoModel, config.DefaultFalVideoModel)
	if in.Duration > 0 {
		payload[orDefault(cfg.VideoDurationField, "duration")] = itoa(in.Duration)
	}
	if strings.TrimSpace(in.ImagePath) != "" {
		if t.c.key() == "" { // report the missing key before reading files
			return nil, fmt.Errorf("%s: fal.ai API key not configured (set [media_gen] fal_key in config.toml or the FAL_KEY environment variable)", tool)
		}
		image, err := t.c.imageInput(in.ImagePath)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", tool, err)
		}
		payload[orDefault(cfg.ImageField, "start_image_url")] = image
		model = orDefault(cfg.ImageToVideoModel, config.DefaultFalImageToVideoModel)
	} else if in.AspectRatio != "" {
		payload["aspect_ratio"] = in.AspectRatio
	}
	out, err := t.c.run(ctx, tool, model, payload, []string{"video", "videos", "output"}, ".mp4")
	if err != nil {
		return nil, err
	}
	return marshal(tool, out, in.Prompt)
}

// MusicTool implements generate_music.
type MusicTool struct{ c *client }

// NewMusicTool builds generate_music from [media_gen] config.
func NewMusicTool(cfg config.MediaGenConfig) *MusicTool { return &MusicTool{c: newClient(cfg)} }

func (t *MusicTool) Name() string { return "generate_music" }

func (t *MusicTool) Description() string {
	return "Generate music or a soundtrack from a text prompt using fal.ai, wait for it to finish and save the audio locally. Returns the saved file path and the source URL. Needs [media_gen] fal_key or FAL_KEY; the model is set in [media_gen] music_model. Paid API: each call costs money."
}

func (t *MusicTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"prompt":{"type":"string","minLength":1,"maxLength":8192,"description":"Style, mood, instruments, tempo."},` +
		`"duration_seconds":{"type":"integer","minimum":1,"maximum":600,"description":"Track length in seconds; model default when omitted."}` +
		`},"required":["prompt"],"additionalProperties":false}`)
}

type musicInput struct {
	Prompt   string `json:"prompt"`
	Duration int    `json:"duration_seconds"`
}

func (t *MusicTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	const tool = "generate_music"
	var in musicInput
	if err := decodeStrict(tool, input, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, fmt.Errorf("%s: prompt is required", tool)
	}
	if len(in.Prompt) > maxPromptLen || in.Duration < 0 || in.Duration > 600 {
		return nil, fmt.Errorf("%s: input field exceeds bound", tool)
	}
	payload := map[string]any{"prompt": in.Prompt}
	if in.Duration > 0 {
		payload[orDefault(t.c.cfg.MusicDurationField, "seconds_total")] = in.Duration
	}
	model := orDefault(t.c.cfg.MusicModel, config.DefaultFalMusicModel)
	out, err := t.c.run(ctx, tool, model, payload, []string{"audio", "audio_file", "music", "output"}, ".wav")
	if err != nil {
		return nil, err
	}
	return marshal(tool, out, in.Prompt)
}

package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"

	"github.com/littfed/max-bot-api-client/pkg/logger"
)

// Option configures an AI Client.
type Option func(*Client)

// WithHTTPClient sets a custom http.Client.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) {
		c.httpClient = httpClient
	}
}

// WithDefaultChatModel sets the fallback chat completion model.
func WithDefaultChatModel(model string) Option {
	return func(c *Client) {
		c.defaultChatModel = model
	}
}

// WithDefaultImageModel sets the fallback image generation model.
func WithDefaultImageModel(model string) Option {
	return func(c *Client) {
		c.defaultImageModel = model
	}
}

// WithDefaultImageProvider sets the optional ?provider=... query parameter for image requests.
func WithDefaultImageProvider(provider string) Option {
	return func(c *Client) {
		c.defaultImageProvider = strings.TrimSpace(provider)
	}
}

// WithDefaultAudioModel sets the fallback audio transcription model.
func WithDefaultAudioModel(model string) Option {
	return func(c *Client) {
		c.defaultAudioModel = model
	}
}

// WithDefaultVisionModel sets the fallback multimodal vision model.
func WithDefaultVisionModel(model string) Option {
	return func(c *Client) {
		c.defaultVisionModel = model
	}
}

// WithTimeout sets a custom request timeout.
func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) {
		c.httpClient.Timeout = timeout
	}
}

// Client is a lightweight, zero-dependency client for OpenAI/Anthropic compatible AI gateways (like go-model-api).
type Client struct {
	endpoint             string
	apiKey               string
	httpClient           *http.Client
	defaultChatModel     string
	defaultImageModel    string
	defaultImageProvider string
	defaultAudioModel    string
	defaultVisionModel   string
}

// NewClient initializes a new AI gateway client.
func NewClient(endpoint string, apiKey string, opts ...Option) *Client {
	cleanEndpoint := strings.TrimRight(endpoint, "/")
	if cleanEndpoint == "" {
		cleanEndpoint = "http://localhost:8080/v1"
	}

	c := &Client{
		endpoint:           cleanEndpoint,
		apiKey:             apiKey,
		httpClient:         &http.Client{Timeout: 90 * time.Second},
		defaultChatModel:   "gpt-4o-mini",
		defaultImageModel:  "flux",
		defaultAudioModel:  "whisper-1",
		defaultVisionModel: "auto",
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// Endpoint returns the configured base endpoint URL.
func (c *Client) Endpoint() string {
	return c.endpoint
}

// Ping checks gateway health and connectivity.
func (c *Client) Ping(ctx context.Context) error {
	pingURL := fmt.Sprintf("%s/models", c.endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pingURL, nil)
	if err != nil {
		return err
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("ai: gateway unreachable at %s: %w", c.endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusUnauthorized {
		return fmt.Errorf("ai: gateway returned status %d", resp.StatusCode)
	}
	return nil
}

// ListModels fetches available model IDs from the gateway's /models endpoint.
func (c *Client) ListModels(ctx context.Context) ([]string, error) {
	modelsURL := fmt.Sprintf("%s/models", c.endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, err
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ai: list models failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("ai: list models returned status %d", resp.StatusCode)
	}

	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil, fmt.Errorf("ai: decode models response: %w", err)
	}

	models := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		if id := strings.TrimSpace(item.ID); id != "" {
			models = append(models, id)
		}
	}
	return models, nil
}

// Chat performs a chat completion request against /chat/completions.
func (c *Client) Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	if req == nil || len(req.Messages) == 0 {
		return nil, errors.New("ai: messages cannot be empty")
	}

	model := req.Model
	if model == "" {
		model = c.defaultChatModel
	}

	payload := map[string]any{
		"model":    model,
		"messages": req.Messages,
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.MaxTokens != nil {
		payload["max_tokens"] = *req.MaxTokens
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("ai: marshal error: %w", err)
	}

	apiURL := fmt.Sprintf("%s/chat/completions", c.endpoint)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}

	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	log := logger.FromContext(ctx)
	log.Debug("ai chat request starting", slog.String("model", model), slog.Int("messages_count", len(req.Messages)))

	start := time.Now()
	resp, err := c.httpClient.Do(httpReq)
	duration := time.Since(start)
	if err != nil {
		log.Error("ai chat request failed", slog.String("model", model), slog.Duration("duration", duration), slog.Any("error", err))
		return nil, fmt.Errorf("ai: request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Error("ai chat read response failed", slog.String("model", model), slog.Any("error", err))
		return nil, fmt.Errorf("ai: read response failed: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Error("ai chat gateway error response",
			slog.String("model", model),
			slog.Int("status_code", resp.StatusCode),
			slog.Duration("duration", duration),
			slog.String("response_body", string(respBody)),
		)
		return nil, fmt.Errorf("ai: gateway error (status %d): %s", resp.StatusCode, string(respBody))
	}

	var rawResp struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}

	if err := json.Unmarshal(respBody, &rawResp); err != nil {
		return nil, fmt.Errorf("ai: unmarshal response failed: %w", err)
	}

	content := ""
	if len(rawResp.Choices) > 0 {
		content = rawResp.Choices[0].Message.Content
	}

	return &ChatResponse{
		ID:               rawResp.ID,
		Model:            rawResp.Model,
		Content:          content,
		PromptTokens:     rawResp.Usage.PromptTokens,
		CompletionTokens: rawResp.Usage.CompletionTokens,
		TotalTokens:      rawResp.Usage.TotalTokens,
		Latency:          time.Since(start),
	}, nil
}

// GenerateImage generates an image from a prompt via /images/generations.
func (c *Client) GenerateImage(ctx context.Context, req *ImageRequest) (*ImageResponse, error) {
	if req == nil || strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("ai: prompt cannot be empty")
	}

	model := req.Model
	if model == "" {
		model = c.defaultImageModel
	}
	size := req.Size
	if size == "" {
		size = "512x512"
	}
	respFormat := req.ResponseFormat
	if respFormat == "" {
		respFormat = "b64_json"
	}

	payload := map[string]any{
		"prompt":          req.Prompt,
		"model":           model,
		"size":            size,
		"response_format": respFormat,
		"n":               1,
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("ai: marshal error: %w", err)
	}

	provider := strings.TrimSpace(req.Provider)
	if provider == "" {
		provider = c.defaultImageProvider
	}

	apiURL := c.buildImageURL("/images/generations", provider)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}

	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	log := logger.FromContext(ctx)
	log.Debug("ai image generation starting", slog.String("model", model), slog.String("prompt", req.Prompt))

	start := time.Now()
	resp, err := c.httpClient.Do(httpReq)
	duration := time.Since(start)
	if err != nil {
		log.Error("ai image generation request failed", slog.String("model", model), slog.Duration("duration", duration), slog.Any("error", err))
		return nil, fmt.Errorf("ai: request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Error("ai image read response failed", slog.String("model", model), slog.Any("error", err))
		return nil, fmt.Errorf("ai: read response failed: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Error("ai image gateway error response",
			slog.String("model", model),
			slog.Int("status_code", resp.StatusCode),
			slog.Duration("duration", duration),
			slog.String("response_body", string(respBody)),
		)
		return nil, fmt.Errorf("ai: gateway error (status %d): %s", resp.StatusCode, string(respBody))
	}

	return c.parseImageResponse(ctx, respBody, model, start)
}

// EditImage edits an existing image using a prompt via multipart POST /images/edits.
func (c *Client) EditImage(ctx context.Context, req *ImageEditRequest) (*ImageResponse, error) {
	if req == nil || len(req.ImageBytes) == 0 {
		return nil, errors.New("ai: image bytes cannot be empty")
	}
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("ai: prompt cannot be empty")
	}

	model := req.Model
	if model == "" {
		model = c.defaultImageModel
	}
	filename := req.Filename
	if filename == "" {
		filename = "image.png"
	}

	bodyBuf := &bytes.Buffer{}
	writer := multipart.NewWriter(bodyBuf)

	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="image"; filename="%s"`, filename))
	mimeType := detectImageContentType(req.ImageBytes, filename)
	h.Set("Content-Type", mimeType)

	part, err := writer.CreatePart(h)
	if err != nil {
		return nil, fmt.Errorf("ai: create form part failed: %w", err)
	}
	if _, err := part.Write(req.ImageBytes); err != nil {
		return nil, fmt.Errorf("ai: write image failed: %w", err)
	}

	_ = writer.WriteField("prompt", req.Prompt)
	if model != "" {
		_ = writer.WriteField("model", model)
	}
	if req.Size != "" {
		_ = writer.WriteField("size", req.Size)
	}
	if req.ResponseFormat != "" {
		_ = writer.WriteField("response_format", req.ResponseFormat)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("ai: close writer failed: %w", err)
	}

	provider := strings.TrimSpace(req.Provider)
	if provider == "" {
		provider = c.defaultImageProvider
	}

	apiURL := c.buildImageURL("/images/edits", provider)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bodyBuf)
	if err != nil {
		return nil, err
	}

	httpReq.Header.Set("Content-Type", writer.FormDataContentType())
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	log := logger.FromContext(ctx)
	log.Debug("ai image edit starting", slog.String("model", model), slog.String("filename", filename), slog.Int("bytes", len(req.ImageBytes)))

	start := time.Now()
	resp, err := c.httpClient.Do(httpReq)
	duration := time.Since(start)
	if err != nil {
		log.Error("ai image edit request failed", slog.String("model", model), slog.Duration("duration", duration), slog.Any("error", err))
		return nil, fmt.Errorf("ai: request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Error("ai image edit read response failed", slog.String("model", model), slog.Any("error", err))
		return nil, fmt.Errorf("ai: read response failed: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Error("ai image edit gateway error response",
			slog.String("model", model),
			slog.Int("status_code", resp.StatusCode),
			slog.Duration("duration", duration),
			slog.String("response_body", string(respBody)),
		)
		return nil, fmt.Errorf("ai: gateway error (status %d): %s", resp.StatusCode, string(respBody))
	}

	return c.parseImageResponse(ctx, respBody, model, start)
}

func detectImageContentType(data []byte, filename string) string {
	detected := http.DetectContentType(data)
	if strings.HasPrefix(detected, "image/") {
		return detected
	}
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(lower, ".webp"):
		return "image/webp"
	default:
		return "image/png"
	}
}

func (c *Client) parseImageResponse(ctx context.Context, respBody []byte, model string, start time.Time) (*ImageResponse, error) {
	var rawResp struct {
		Created int64 `json:"created"`
		Data    []struct {
			URL     string `json:"url"`
			B64JSON string `json:"b64_json"`
		} `json:"data"`
	}

	if err := json.Unmarshal(respBody, &rawResp); err != nil {
		return nil, fmt.Errorf("ai: unmarshal image response failed: %w", err)
	}

	if len(rawResp.Data) == 0 {
		return nil, errors.New("ai: empty data in image response")
	}

	var imgBytes []byte
	imgURL := c.normalizeImageURL(rawResp.Data[0].URL)

	if rawResp.Data[0].B64JSON != "" {
		b, err := base64.StdEncoding.DecodeString(rawResp.Data[0].B64JSON)
		if err != nil {
			return nil, fmt.Errorf("ai: failed to decode b64_json: %w", err)
		}
		imgBytes = b
	} else if imgURL != "" {
		// Download image bytes from URL
		downloadReq, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
		if err == nil {
			if c.apiKey != "" && c.isGatewayURL(imgURL) {
				downloadReq.Header.Set("Authorization", "Bearer "+c.apiKey)
			}
			dlResp, dlErr := c.httpClient.Do(downloadReq)
			if dlErr == nil && dlResp.StatusCode == http.StatusOK {
				imgBytes, _ = io.ReadAll(dlResp.Body)
				_ = dlResp.Body.Close()
			}
		}
	}

	return &ImageResponse{
		Data:    imgBytes,
		URL:     imgURL,
		Model:   model,
		Latency: time.Since(start),
	}, nil
}

func (c *Client) buildImageURL(path, provider string) string {
	apiURL := fmt.Sprintf("%s%s", c.endpoint, path)
	if provider != "" {
		apiURL += "?provider=" + url.QueryEscape(provider)
	}
	return apiURL
}

func (c *Client) gatewayBaseOrigin() string {
	parsed, err := url.Parse(c.endpoint)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}

func (c *Client) isGatewayURL(rawURL string) bool {
	origin := c.gatewayBaseOrigin()
	if origin == "" {
		return false
	}
	return strings.HasPrefix(rawURL, origin+"/") || rawURL == origin
}

func (c *Client) normalizeImageURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	origin := c.gatewayBaseOrigin()
	if origin == "" {
		return trimmed
	}
	if strings.HasPrefix(trimmed, "/") {
		return origin + trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	host := strings.ToLower(parsed.Hostname())
	if (host == "localhost" || host == "127.0.0.1") && !strings.Contains(strings.ToLower(origin), host) {
		return origin + parsed.RequestURI()
	}
	return trimmed
}

// TranscribeAudio sends audio bytes to /audio/transcriptions (Whisper STT).
func (c *Client) TranscribeAudio(ctx context.Context, req *AudioRequest) (*AudioResponse, error) {
	if req == nil || len(req.AudioBytes) == 0 {
		return nil, errors.New("ai: audio bytes cannot be empty")
	}

	model := req.Model
	if model == "" {
		model = c.defaultAudioModel
	}
	filename := req.Filename
	if filename == "" {
		filename = "audio.wav"
	}

	bodyBuf := &bytes.Buffer{}
	writer := multipart.NewWriter(bodyBuf)

	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
	mimeType := "audio/wav"
	lower := strings.ToLower(filename)
	if strings.HasSuffix(lower, ".mp3") {
		mimeType = "audio/mpeg"
	} else if strings.HasSuffix(lower, ".ogg") || strings.HasSuffix(lower, ".oga") || strings.HasSuffix(lower, ".opus") {
		mimeType = "audio/ogg"
	} else if strings.HasSuffix(lower, ".webm") {
		mimeType = "audio/webm"
	} else if strings.HasSuffix(lower, ".flac") {
		mimeType = "audio/flac"
	} else if strings.HasSuffix(lower, ".m4a") {
		mimeType = "audio/m4a"
	} else if strings.HasSuffix(lower, ".aac") {
		mimeType = "audio/aac"
	}
	h.Set("Content-Type", mimeType)

	part, err := writer.CreatePart(h)
	if err != nil {
		return nil, fmt.Errorf("ai: create form part failed: %w", err)
	}
	if _, err := part.Write(req.AudioBytes); err != nil {
		return nil, fmt.Errorf("ai: write audio failed: %w", err)
	}

	_ = writer.WriteField("model", model)
	if req.Language != "" {
		_ = writer.WriteField("language", req.Language)
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("ai: close writer failed: %w", err)
	}

	apiURL := fmt.Sprintf("%s/audio/transcriptions", c.endpoint)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bodyBuf)
	if err != nil {
		return nil, err
	}

	httpReq.Header.Set("Content-Type", writer.FormDataContentType())
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	log := logger.FromContext(ctx)
	log.Debug("ai audio transcription starting", slog.String("model", model), slog.String("filename", filename), slog.Int("bytes", len(req.AudioBytes)))

	start := time.Now()
	resp, err := c.httpClient.Do(httpReq)
	duration := time.Since(start)
	if err != nil {
		log.Error("ai audio transcription request failed", slog.String("model", model), slog.Duration("duration", duration), slog.Any("error", err))
		return nil, fmt.Errorf("ai: request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		log.Error("ai audio read response failed", slog.String("model", model), slog.Any("error", err))
		return nil, fmt.Errorf("ai: read response failed: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Error("ai audio transcription gateway error response",
			slog.String("model", model),
			slog.Int("status_code", resp.StatusCode),
			slog.Duration("duration", duration),
			slog.String("response_body", string(respBody)),
		)
		return nil, fmt.Errorf("ai: gateway error (status %d): %s", resp.StatusCode, string(respBody))
	}

	var rawResp struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(respBody, &rawResp); err != nil {
		return nil, fmt.Errorf("ai: unmarshal audio response failed: %w", err)
	}

	return &AudioResponse{
		Text:    rawResp.Text,
		Model:   model,
		Latency: time.Since(start),
	}, nil
}

// Vision performs a multimodal vision analysis request against /chat/completions.
func (c *Client) Vision(ctx context.Context, req *VisionRequest) (*ChatResponse, error) {
	if req == nil {
		return nil, errors.New("ai: vision request cannot be nil")
	}

	model := req.Model
	if model == "" {
		model = c.defaultVisionModel
	}

	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		prompt = "Опиши подробно, что изображено на картинке. Если на ней присутствует текст, приведи точную расшифровку (OCR)."
	}

	var userMsg ChatMessage
	if len(req.ImageBytes) > 0 {
		userMsg = NewMultimodalMessageWithBytes(prompt, req.MimeType, req.ImageBytes)
	} else if req.ImageURL != "" {
		userMsg = NewMultimodalMessage(prompt, req.ImageURL)
	} else {
		return nil, errors.New("ai: either ImageBytes or ImageURL must be provided for vision")
	}

	messages := []ChatMessage{
		NewTextMessage(RoleSystem, "Ты эксперт по компьютерному зрению и анализу изображений. Внимательно изучай детали картинок и давай четкие, структурированные ответы на русском языке."),
		userMsg,
	}

	return c.Chat(ctx, &ChatRequest{
		Model:       model,
		Messages:    messages,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	})
}

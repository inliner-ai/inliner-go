package inliner

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultAPIURL   = "https://api.inliner.ai"
	DefaultImageURL = "https://img.inliner.ai"
)

type Client struct {
	APIKey     string
	APIURL     string
	ImageURL   string
	HTTPClient *http.Client
}

type ClientOptions struct {
	APIURL     string
	ImageURL   string
	HTTPClient *http.Client
}

// NewClient creates a new Inliner API client
func NewClient(apiKey string, opts *ClientOptions) *Client {
	c := &Client{
		APIKey:     apiKey,
		APIURL:     DefaultAPIURL,
		ImageURL:   DefaultImageURL,
		HTTPClient: &http.Client{Timeout: 60 * time.Second},
	}
	if opts != nil {
		if opts.APIURL != "" {
			c.APIURL = strings.TrimRight(opts.APIURL, "/")
		}
		if opts.ImageURL != "" {
			c.ImageURL = strings.TrimRight(opts.ImageURL, "/")
		}
		if opts.HTTPClient != nil {
			c.HTTPClient = opts.HTTPClient
		}
	}
	return c
}

type InlinerError struct {
	StatusCode int
	Message    string
}

func (e *InlinerError) Error() string {
	return fmt.Sprintf("Inliner API error %d: %s", e.StatusCode, e.Message)
}

func (c *Client) doRequest(method, path string, body io.Reader, contentType string) ([]byte, error) {
	reqURL := fmt.Sprintf("%s/%s", c.APIURL, strings.TrimLeft(path, "/"))
	req, err := http.NewRequest(method, reqURL, body)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	} else if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode >= 400 {
		var errResp struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(respBody, &errResp); err == nil && errResp.Message != "" {
			return nil, &InlinerError{StatusCode: resp.StatusCode, Message: errResp.Message}
		}
		return nil, &InlinerError{StatusCode: resp.StatusCode, Message: string(respBody)}
	}

	return respBody, nil
}

// --- Types ---

type GenerateOptions struct {
	Project  string `json:"project"`
	Prompt   string `json:"prompt"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Format   string `json:"extension,omitempty"` // defaults to png usually, but user can pass jpg
	SmartURL bool   `json:"-"`
}

type ImageResult struct {
	Data        []byte
	URL         string
	ContentPath string
}

type SearchOptions struct {
	Expression string
	SortBy     string
	Direction  string
	MaxResults int
	NextCursor string
}

// --- Generation Methods ---

func (c *Client) GenerateImage(opts GenerateOptions) (*ImageResult, error) {
	if opts.Format == "" {
		opts.Format = "png"
	}
	slug := Slugify(opts.Prompt)

	if opts.SmartURL {
		// Recommend slug
		reqBody, _ := json.Marshal(map[string]interface{}{
			"prompt":    opts.Prompt,
			"project":   opts.Project,
			"width":     opts.Width,
			"height":    opts.Height,
			"extension": opts.Format,
		})
		if resp, err := c.doRequest("POST", "url/recommend", bytes.NewBuffer(reqBody), ""); err == nil {
			var rec struct {
				RecommendedSlug string `json:"recommended_slug"`
			}
			if json.Unmarshal(resp, &rec) == nil && rec.RecommendedSlug != "" {
				slug = rec.RecommendedSlug
			}
		}
	}

	reqBody, _ := json.Marshal(map[string]interface{}{
		"prompt":    opts.Prompt,
		"project":   opts.Project,
		"slug":      slug,
		"width":     opts.Width,
		"height":    opts.Height,
		"extension": opts.Format,
	})

	resp, err := c.doRequest("POST", "content/generate", bytes.NewBuffer(reqBody), "")
	if err != nil {
		return nil, err
	}

	var result map[string]interface{}
	if err := json.Unmarshal(resp, &result); err != nil {
		return nil, err
	}

	promptStr, _ := result["prompt"].(string)
	contentPath := strings.TrimLeft(promptStr, "/")
	if contentPath == "" {
		contentPath = fmt.Sprintf("%s/%s.%s", opts.Project, slug, opts.Format)
	}

	if ma, ok := result["mediaAsset"].(map[string]interface{}); ok {
		if dataStr, ok := ma["data"].(string); ok && dataStr != "" {
			parts := strings.Split(dataStr, ",")
			if len(parts) == 2 {
				decoded, _ := base64.StdEncoding.DecodeString(parts[1])
				return &ImageResult{
					Data:        decoded,
					URL:         fmt.Sprintf("%s/%s", c.ImageURL, contentPath),
					ContentPath: contentPath,
				}, nil
			}
		}
	}

	return c.PollImage(contentPath, "Generating", 180)
}

func (c *Client) PollImage(contentPath, label string, maxSeconds int) (*ImageResult, error) {
	jsonPath := fmt.Sprintf("content/request-json/%s", contentPath)
	imgURL := fmt.Sprintf("%s/%s", c.ImageURL, contentPath)
	
	maxAttempts := maxSeconds / 3

	for i := 0; i < maxAttempts; i++ {
		reqURL := fmt.Sprintf("%s/%s", c.APIURL, jsonPath)
		req, _ := http.NewRequest("GET", reqURL, nil)
		req.Header.Set("Authorization", "Bearer "+c.APIKey)

		resp, err := c.HTTPClient.Do(req)
		if err == nil {
			if resp.StatusCode == 200 {
				body, _ := io.ReadAll(resp.Body)
				var data map[string]interface{}
				json.Unmarshal(body, &data)
				
				if ma, ok := data["mediaAsset"].(map[string]interface{}); ok {
					if b64, ok := ma["data"].(string); ok && b64 != "" {
						parts := strings.Split(b64, ",")
						if len(parts) == 2 {
							decoded, _ := base64.StdEncoding.DecodeString(parts[1])
							resp.Body.Close()
							return &ImageResult{Data: decoded, URL: imgURL, ContentPath: contentPath}, nil
						}
					}
				}

				// Fallback to CDN
				cdnReq, _ := http.NewRequest("GET", imgURL, nil)
				cdnResp, cdnErr := c.HTTPClient.Do(cdnReq)
				if cdnErr == nil && cdnResp.StatusCode == 200 {
					imgData, _ := io.ReadAll(cdnResp.Body)
					cdnResp.Body.Close()
					resp.Body.Close()
					return &ImageResult{Data: imgData, URL: imgURL, ContentPath: contentPath}, nil
				}
				if cdnErr == nil { cdnResp.Body.Close() }
			} else if resp.StatusCode != 202 {
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				return nil, fmt.Errorf("%s failed (%d): %s", label, resp.StatusCode, string(body))
			}
			resp.Body.Close()
		}

		time.Sleep(3 * time.Second)
	}

	return nil, fmt.Errorf("%s timed out after %ds", label, maxSeconds)
}

// --- Asset Management ---

func (c *Client) Search(opts SearchOptions) ([]map[string]interface{}, error) {
	params := url.Values{}
	params.Add("expression", opts.Expression)
	if opts.SortBy != "" { params.Add("sort_by", opts.SortBy) }
	if opts.Direction != "" { params.Add("direction", opts.Direction) }
	if opts.MaxResults > 0 { params.Add("max_results", strconv.Itoa(opts.MaxResults)) }
	if opts.NextCursor != "" { params.Add("next_cursor", opts.NextCursor) }

	resp, err := c.doRequest("GET", "content/search?"+params.Encode(), nil, "")
	if err != nil { return nil, err }

	// Search returns array of items directly based on JS client structure
	var result []map[string]interface{}
	if err := json.Unmarshal(resp, &result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c *Client) AddTags(contentIDs []string, tags []string) error {
	body, _ := json.Marshal(map[string]interface{}{
		"contentIds": contentIDs,
		"tags":       tags,
	})
	_, err := c.doRequest("POST", "content/tags", bytes.NewBuffer(body), "")
	return err
}

func (c *Client) RemoveTags(contentIDs []string, tags []string) error {
	body, _ := json.Marshal(map[string]interface{}{
		"contentIds": contentIDs,
		"tags":       tags,
	})
	_, err := c.doRequest("POST", "content/tags/remove", bytes.NewBuffer(body), "")
	return err
}

// --- Helpers ---

func Slugify(text string) string {
	text = strings.ToLower(text)
	reg, _ := regexp.Compile("[^a-z0-9-]+")
	text = reg.ReplaceAllString(text, "-")
	reg2, _ := regexp.Compile("-+")
	text = reg2.ReplaceAllString(text, "-")
	return strings.Trim(text, "-")
}

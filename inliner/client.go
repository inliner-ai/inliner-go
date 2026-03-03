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
	"path/filepath"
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
	} else if body != nil && contentType == "" {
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
	Format   string `json:"extension,omitempty"`
	SmartURL bool   `json:"-"`
}

type EditOptions struct {
	Project     string `json:"project,omitempty"`
	Instruction string `json:"instruction"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	Format      string `json:"format,omitempty"`
}

type UploadOptions struct {
	Project      string
	Slug         string
	Title        string
	Description  string
	Tags         []string
	CollectionID string
}

type ImageResult struct {
	Data        []byte
	URL         string
	ContentPath string
}

type ListImagesOptions struct {
	ProjectID string
	Page      int
	PageSize  int
	Search    string
}

type SearchOptions struct {
	Expression string
	SortBy     string
	Direction  string
	MaxResults int
	NextCursor string
}

type MetadataUpdateOptions struct {
	Title          *string                `json:"title,omitempty"`
	Description    *string                `json:"description,omitempty"`
	AltText        *string                `json:"altText,omitempty"`
	Caption        *string                `json:"caption,omitempty"`
	CustomMetadata map[string]interface{} `json:"customMetadata,omitempty"`
}

type Project struct {
	Project     string `json:"project"`
	DisplayName string `json:"displayName"`
	Description string `json:"description,omitempty"`
	IsDefault   bool   `json:"isDefault,omitempty"`
}

// --- Generation & Editing ---

func (c *Client) GenerateImage(opts GenerateOptions) (*ImageResult, error) {
	if opts.Format == "" {
		opts.Format = "png"
	}
	slug := Slugify(opts.Prompt)

	if opts.SmartURL {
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

func (c *Client) EditImage(source interface{}, opts EditOptions) (*ImageResult, error) {
	if opts.Format == "" {
		opts.Format = "png"
	}
	editSlug := Slugify(opts.Instruction)
	dims := ""
	if opts.Width > 0 && opts.Height > 0 {
		dims = fmt.Sprintf("_%dx%d", opts.Width, opts.Height)
	}

	if sourceStr, ok := source.(string); ok && strings.HasPrefix(sourceStr, "http") {
		u, err := url.Parse(sourceStr)
		if err != nil {
			return nil, err
		}
		basePath := strings.TrimLeft(u.Path, "/")
		contentPath := fmt.Sprintf("%s/%s%s.%s", basePath, editSlug, dims, opts.Format)
		return c.PollImage(contentPath, "Editing", 180)
	}

	// Local file source
	if opts.Project == "" {
		return nil, fmt.Errorf("project is required when editing local files")
	}

	var fileData []byte
	switch s := source.(type) {
	case []byte:
		fileData = s
	case io.Reader:
		fileData, _ = io.ReadAll(s)
	default:
		return nil, fmt.Errorf("invalid source type for local file edit")
	}

	uploadName := fmt.Sprintf("edit-source-%d", time.Now().Unix())
	upload, err := c.UploadImage(fileData, uploadName+".png", UploadOptions{
		Project: opts.Project,
		Slug:    uploadName,
	})
	if err != nil {
		return nil, err
	}

	// upload.ContentPath already has the project/slug.ext
	basePath := strings.TrimSuffix(upload.ContentPath, filepath.Ext(upload.ContentPath))
	contentPath := fmt.Sprintf("%s/%s%s.%s", basePath, editSlug, dims, opts.Format)
	return c.PollImage(contentPath, "Editing", 180)
}

func (c *Client) PollImage(contentPath, label string, maxSeconds int) (*ImageResult, error) {
	jsonPath := fmt.Sprintf("content/request-json/%s", contentPath)
	imgURL := fmt.Sprintf("%s/%s", c.ImageURL, contentPath)
	maxAttempts := maxSeconds / 3

	for i := 0; i < maxAttempts; i++ {
		resp, err := c.doRequest("GET", jsonPath, nil, "")
		if err == nil {
			var data map[string]interface{}
			json.Unmarshal(resp, &data)
			
			if ma, ok := data["mediaAsset"].(map[string]interface{}); ok {
				if b64, ok := ma["data"].(string); ok && b64 != "" {
					parts := strings.Split(b64, ",")
					if len(parts) == 2 {
						decoded, _ := base64.StdEncoding.DecodeString(parts[1])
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
				return &ImageResult{Data: imgData, URL: imgURL, ContentPath: contentPath}, nil
			}
			if cdnErr == nil { cdnResp.Body.Close() }
		}

		time.Sleep(3 * time.Second)
	}

	return nil, fmt.Errorf("%s timed out after %ds", label, maxSeconds)
}

// --- Asset Management ---

func (c *Client) UploadImage(file interface{}, filename string, opts UploadOptions) (*ImageResult, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}

	switch f := file.(type) {
	case []byte:
		part.Write(f)
	case io.Reader:
		io.Copy(part, f)
	default:
		return nil, fmt.Errorf("invalid file type for upload")
	}

	writer.WriteField("project", opts.Project)
	slug := opts.Slug
	if slug == "" {
		slug = Slugify(strings.TrimSuffix(filename, filepath.Ext(filename)))
	}
	writer.WriteField("prompt", slug)

	if opts.Title != "" { writer.WriteField("title", opts.Title) }
	if opts.Description != "" { writer.WriteField("description", opts.Description) }
	if opts.CollectionID != "" { writer.WriteField("collectionId", opts.CollectionID) }

	writer.Close()

	// Tags as query params
	params := url.Values{}
	for _, tag := range opts.Tags {
		params.Add("tags[]", tag)
	}

	path := "content/upload"
	if len(params) > 0 {
		path += "?" + params.Encode()
	}

	resp, err := c.doRequest("POST", path, &body, writer.FormDataContentType())
	if err != nil {
		return nil, err
	}

	var result map[string]interface{}
	json.Unmarshal(resp, &result)

	// Inliner upload returns a success object with content details
	if content, ok := result["content"].(map[string]interface{}); ok {
		prompt, _ := content["prompt"].(string)
		path := strings.TrimLeft(prompt, "/")
		return &ImageResult{
			URL:         fmt.Sprintf("%s/%s", c.ImageURL, path),
			ContentPath: path,
		}, nil
	}

	return nil, fmt.Errorf("upload succeeded but returned unexpected response")
}

func (c *Client) ListImages(opts ListImagesOptions) (map[string]interface{}, error) {
	params := url.Values{}
	if opts.ProjectID != "" { params.Add("projectId", opts.ProjectID) }
	if opts.Page > 0 { params.Add("page", strconv.Itoa(opts.Page)) }
	if opts.PageSize > 0 { params.Add("pageSize", strconv.Itoa(opts.PageSize)) }
	if opts.Search != "" { params.Add("search", opts.Search) }

	resp, err := c.doRequest("GET", "content/images?"+params.Encode(), nil, "")
	if err != nil { return nil, err }

	var result map[string]interface{}
	json.Unmarshal(resp, &result)
	return result, nil
}

func (c *Client) Search(opts SearchOptions) (map[string]interface{}, error) {
	params := url.Values{}
	params.Add("expression", opts.Expression)
	if opts.SortBy != "" { params.Add("sort_by", opts.SortBy) }
	if opts.Direction != "" { params.Add("direction", opts.Direction) }
	if opts.MaxResults > 0 { params.Add("max_results", strconv.Itoa(opts.MaxResults)) }
	if opts.NextCursor != "" { params.Add("next_cursor", opts.NextCursor) }

	resp, err := c.doRequest("GET", "content/search?"+params.Encode(), nil, "")
	if err != nil { return nil, err }

	// The Search endpoint returns an array of items, but we wrap it for consistency if needed
	// Actually backend returns { items: [], next_cursor: ... } for Search?
	// Let's verify: In controller it returns array directly for content/search?
	// Wait, controller searchContent returns `return res.json(results);` which is `any[]`.
	// Let's check the code again.
	var items []interface{}
	if err := json.Unmarshal(resp, &items); err == nil {
		return map[string]interface{}{"items": items}, nil
	}
	
	var result map[string]interface{}
	json.Unmarshal(resp, &result)
	return result, nil
}

func (c *Client) DeleteImages(contentIDs []string) error {
	body, _ := json.Marshal(map[string]interface{}{"contentIds": contentIDs})
	_, err := c.doRequest("POST", "content/delete", bytes.NewBuffer(body), "")
	return err
}

func (c *Client) RenameImage(contentID, newURL string) error {
	body, _ := json.Marshal(map[string]interface{}{"newUrl": newURL})
	_, err := c.doRequest("POST", fmt.Sprintf("content/rename/%s", contentID), bytes.NewBuffer(body), "")
	return err
}

// --- Tagging ---

func (c *Client) GetAllTags() ([]interface{}, error) {
	resp, err := c.doRequest("GET", "content/tags", nil, "")
	if err != nil { return nil, err }
	var tags []interface{}
	json.Unmarshal(resp, &tags)
	return tags, nil
}

func (c *Client) AddTags(contentIDs []string, tags []string) error {
	body, _ := json.Marshal(map[string]interface{}{"contentIds": contentIDs, "tags": tags})
	_, err := c.doRequest("POST", "content/tags", bytes.NewBuffer(body), "")
	return err
}

func (c *Client) RemoveTags(contentIDs []string, tags []string) error {
	body, _ := json.Marshal(map[string]interface{}{"contentIds": contentIDs, "tags": tags})
	_, err := c.doRequest("POST", "content/tags/remove", bytes.NewBuffer(body), "")
	return err
}

func (c *Client) ReplaceTags(contentIDs []string, tags []string) error {
	body, _ := json.Marshal(map[string]interface{}{"contentIds": contentIDs, "tags": tags})
	_, err := c.doRequest("POST", "content/tags/replace", bytes.NewBuffer(body), "")
	return err
}

func (c *Client) UpdateMetadata(contentIDs []string, metadata MetadataUpdateOptions) error {
	body, _ := json.Marshal(map[string]interface{}{
		"contentIds": contentIDs,
		"metadata":   metadata,
	})
	_, err := c.doRequest("POST", "content/metadata", bytes.NewBuffer(body), "")
	return err
}

// --- Projects ---

func (c *Client) ListProjects() ([]Project, error) {
	resp, err := c.doRequest("GET", "account/projects", nil, "")
	if err != nil { return nil, err }
	var result struct {
		Projects []Project `json:"projects"`
	}
	json.Unmarshal(resp, &result)
	return result.Projects, nil
}

func (c *Client) CreateProject(p Project) (*Project, error) {
	body, _ := json.Marshal(p)
	resp, err := c.doRequest("POST", "account/projects", bytes.NewBuffer(body), "")
	if err != nil { return nil, err }
	var result struct {
		Success bool    `json:"success"`
		Project Project `json:"project"`
	}
	json.Unmarshal(resp, &result)
	return &result.Project, nil
}

func (c *Client) GetProjectDetails(projectID string) (*Project, error) {
	resp, err := c.doRequest("GET", fmt.Sprintf("account/projects/%s", projectID), nil, "")
	if err != nil { return nil, err }
	var p Project
	json.Unmarshal(resp, &p)
	return &p, nil
}

// --- Helpers ---

func (c *Client) BuildImageUrl(project, description string, width, height int, format string) string {
	if format == "" { format = "png" }
	return fmt.Sprintf("%s/%s/%s_%dx%d.%s", c.ImageURL, project, Slugify(description), width, height, format)
}

func Slugify(text string) string {
	text = strings.ToLower(text)
	reg, _ := regexp.Compile("[^a-z0-9-]+")
	text = reg.ReplaceAllString(text, "-")
	reg2, _ := regexp.Compile("-+")
	text = reg2.ReplaceAllString(text, "-")
	return strings.Trim(text, "-")
}

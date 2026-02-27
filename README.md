# inliner-go

The official Go (Golang) client for [Inliner.ai](https://inliner.ai). Generate, edit, and manage AI images with a high-performance, type-safe API.

## Installation

```bash
go get github.com/inliner-ai/inliner-go
```

## Quick Start

```go
package main

import (
	"fmt"
	"log"
	"github.com/inliner-ai/inliner-go/inliner"
)

func main() {
	client := inliner.NewClient("YOUR_INLINER_API_KEY", nil)

	// 1. Generate a new image (polls until complete)
	result, err := client.GenerateImage(inliner.GenerateOptions{
		Project: "marketing",
		Prompt:  "a futuristic neon lizard catching a fly",
		Width:   800,
		Height:  600,
	})
	if err != nil {
		log.Fatal(err)
	}
	
	fmt.Printf("Generated URL: %s
", result.URL)
	// result.Data contains the raw []byte of the image

	// 2. Add tags to existing images
	err = client.AddTags([]string{"uuid-abc-123"}, []string{"nature", "wildlife"})
	
	// 3. Search with multi-tag filtering (AND logic)
	images, err := client.Search(inliner.SearchOptions{
		Expression: "tags:nature AND tags:wildlife",
		MaxResults: 10,
	})
	if err == nil {
		fmt.Printf("Found %d images
", len(images))
	}
}
```

## Features

- **Image Generation**: High-quality AI image generation with "Smart URL" support.
- **AI Asset Management**: Automatically analyze, tag, and organize your entire library.
- **Multi-Tag Filtering**: Find assets instantly using the Inliner search expression engine.
- **High Performance**: Built on standard `net/http` for safe concurrent use in goroutines.

## License
MIT

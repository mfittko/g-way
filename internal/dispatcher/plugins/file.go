package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"

	"github.com/sofatutor/llm-proxy/internal/dispatcher"
	"github.com/sofatutor/llm-proxy/internal/utils"
)

// FilePlugin implements file-based event logging
type FilePlugin struct {
	filePath string
	file     *os.File
	partial  []byte // encoded batch of a write that stopped
	written  int    // number of bytes of partial that are in the file
}

// NewFilePlugin creates a new file plugin
func NewFilePlugin() *FilePlugin {
	return &FilePlugin{}
}

// Init initializes the file plugin with configuration
func (p *FilePlugin) Init(cfg map[string]string) error {
	filePath, ok := cfg["endpoint"]
	if !ok || filePath == "" {
		return fmt.Errorf("file plugin requires 'endpoint' configuration (file path)")
	}

	p.filePath = filePath

	// Open file for writing
	file, modeErr, err := utils.OpenAppend(filePath)
	if err != nil {
		return fmt.Errorf("failed to open file %s: %w", filePath, err)
	}
	if modeErr != nil {
		log.Printf("[file] Warning: failed to remove the rights of other users from the event file: %v", modeErr)
	}

	p.file = file
	return nil
}

// SendEvents writes events to the file as JSONL (JSON Lines)
func (p *FilePlugin) SendEvents(ctx context.Context, events []dispatcher.EventPayload) error {
	if p.file == nil {
		return fmt.Errorf("file plugin not initialized")
	}

	var data []byte
	for _, event := range events {
		line, err := json.Marshal(event)
		if err != nil {
			return &dispatcher.PermanentBackendError{Msg: "failed to encode an event for the file"}
		}
		data = append(append(data, line...), '\n')
	}

	// Continue a write that stopped, but never with another batch
	if !bytes.Equal(data, p.partial) {
		p.partial, p.written = data, 0
	}
	n, err := p.file.Write(data[p.written:])
	p.written += n
	if err != nil {
		return fmt.Errorf("failed to write to file: %w", err)
	}
	p.partial, p.written = nil, 0

	// The batch is in the file, so another attempt would only append it again.
	if err := p.file.Sync(); err != nil {
		log.Printf("[file] Failed to sync: %v", err)
	}

	return nil
}

// Close closes the file
func (p *FilePlugin) Close() error {
	if p.file != nil {
		return p.file.Close()
	}
	return nil
}

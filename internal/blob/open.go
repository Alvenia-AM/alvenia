// SPDX-License-Identifier: EUPL-1.2

package blob

import (
	"encoding/json"
	"errors"
	"fmt"
)

// FileConfig is the configuration of a FileStore.
type FileConfig struct {
	Path string `json:"path"`
}

// Open builds the store of a blob store record: its type and its JSON configuration.
func Open(
	typ string,
	config []byte,
) (Store, error) {
	switch typ {
	case "file":
		var cfg FileConfig
		if err := json.Unmarshal(config, &cfg); err != nil {
			return nil, fmt.Errorf("file blob store configuration: %w", err)
		}
		if cfg.Path == "" {
			return nil, errors.New("file blob store configuration: path is required")
		}
		return NewFileStore(cfg.Path)
	case "s3":
		var cfg S3Config
		if err := json.Unmarshal(config, &cfg); err != nil {
			return nil, fmt.Errorf("s3 blob store configuration: %w", err)
		}
		if cfg.Endpoint == "" || cfg.Bucket == "" {
			return nil, errors.New("s3 blob store configuration: endpoint and bucket are required")
		}
		return NewS3Store(cfg)
	default:
		return nil, fmt.Errorf("unknown blob store type %q", typ)
	}
}

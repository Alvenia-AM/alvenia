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
	// Each store is returned only without error: a nil *FileStore in a Store would not be a nil Store.
	switch typ {
	case "file":
		s, err := OpenFile(config)
		if err != nil {
			return nil, err
		}
		return s, nil
	case "s3":
		s, err := OpenS3(config)
		if err != nil {
			return nil, err
		}
		return s, nil
	default:
		return nil, fmt.Errorf("unknown blob store type %q", typ)
	}
}

// OpenFile builds a FileStore from its JSON configuration.
func OpenFile(
	config []byte,
) (*FileStore, error) {
	var cfg FileConfig
	if err := json.Unmarshal(config, &cfg); err != nil {
		return nil, fmt.Errorf("file blob store configuration: %w", err)
	}
	if cfg.Path == "" {
		return nil, errors.New("file blob store configuration: path is required")
	}
	return NewFileStore(cfg.Path)
}

// OpenS3 builds an S3Store from its JSON configuration.
func OpenS3(
	config []byte,
) (*S3Store, error) {
	var cfg S3Config
	if err := json.Unmarshal(config, &cfg); err != nil {
		return nil, fmt.Errorf("s3 blob store configuration: %w", err)
	}
	if cfg.Endpoint == "" || cfg.Bucket == "" {
		return nil, errors.New("s3 blob store configuration: endpoint and bucket are required")
	}
	return NewS3Store(cfg)
}

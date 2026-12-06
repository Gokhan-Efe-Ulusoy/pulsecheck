package config

import (
	"testing"
	"time"
)

func TestConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     *Config
		wantErr bool
	}{
		{
			name: "valid config",
			cfg: &Config{
				InputFile:  "targets.txt",
				Workers:    10,
				Timeout:    5 * time.Second,
				Retries:    1,
				Format:     "table",
				OutputFile: "stdout",
			},
			wantErr: false,
		},
		{
			name: "missing input file",
			cfg: &Config{
				InputFile:  "",
				Workers:    10,
				Timeout:    5 * time.Second,
				Retries:    1,
				Format:     "table",
				OutputFile: "stdout",
			},
			wantErr: true,
		},
		{
			name: "zero workers",
			cfg: &Config{
				InputFile:  "targets.txt",
				Workers:    0,
				Timeout:    5 * time.Second,
				Retries:    1,
				Format:     "table",
				OutputFile: "stdout",
			},
			wantErr: true,
		},
		{
			name: "negative workers",
			cfg: &Config{
				InputFile:  "targets.txt",
				Workers:    -1,
				Timeout:    5 * time.Second,
				Retries:    1,
				Format:     "table",
				OutputFile: "stdout",
			},
			wantErr: true,
		},
		{
			name: "zero timeout",
			cfg: &Config{
				InputFile:  "targets.txt",
				Workers:    10,
				Timeout:    0,
				Retries:    1,
				Format:     "table",
				OutputFile: "stdout",
			},
			wantErr: true,
		},
		{
			name: "negative retries",
			cfg: &Config{
				InputFile:  "targets.txt",
				Workers:    10,
				Timeout:    5 * time.Second,
				Retries:    -1,
				Format:     "table",
				OutputFile: "stdout",
			},
			wantErr: true,
		},
		{
			name: "invalid format",
			cfg: &Config{
				InputFile:  "targets.txt",
				Workers:    10,
				Timeout:    5 * time.Second,
				Retries:    1,
				Format:     "xml",
				OutputFile: "stdout",
			},
			wantErr: true,
		},
		{
			name: "valid json format",
			cfg: &Config{
				InputFile:  "targets.txt",
				Workers:    10,
				Timeout:    5 * time.Second,
				Retries:    1,
				Format:     "json",
				OutputFile: "stdout",
			},
			wantErr: false,
		},
		{
			name: "valid csv format",
			cfg: &Config{
				InputFile:  "targets.txt",
				Workers:    10,
				Timeout:    5 * time.Second,
				Retries:    1,
				Format:     "csv",
				OutputFile: "stdout",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.cfg.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Config.Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

package config

import "github.com/Rivermooter/Warden/compact"

type Context struct {
	compact.Policy `yaml:",inline"`
	SummaryModel   *Model `yaml:"summary_model"`
	Collect        string `yaml:"collect"`
}

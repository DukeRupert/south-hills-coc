package data

import (
	"embed"
	"log/slog"
	"os"

	"gopkg.in/yaml.v3"
)

//go:embed leadership.yaml ministries.yaml
var dataFS embed.FS

type StaffMember struct {
	Name  string `yaml:"name"`
	Role  string `yaml:"role"`
	Email string `yaml:"email"`
	Image string `yaml:"image"`
	Bio   string `yaml:"bio"`
}

type Elder struct {
	Name  string `yaml:"name"`
	Image string `yaml:"image"`
}

type Deacon struct {
	Name       string `yaml:"name"`
	Department string `yaml:"department"`
	Image      string `yaml:"image"`
}

type LeadershipData struct {
	Staff   []StaffMember `yaml:"staff"`
	Elders  []Elder       `yaml:"elders"`
	Deacons []Deacon      `yaml:"deacons"`
}

type Ministry struct {
	Name        string `yaml:"name"`
	Slug        string `yaml:"slug"`
	Description string `yaml:"description"`
	Contact     string `yaml:"contact"`
}

type MinistriesData struct {
	Growth         []Ministry `yaml:"growth"`
	NextGeneration []Ministry `yaml:"nextGeneration"`
	Service        []Ministry `yaml:"service"`
}

func LoadLeadership() *LeadershipData {
	b, err := dataFS.ReadFile("leadership.yaml")
	if err != nil {
		fatal("read embedded data failed", "file", "leadership.yaml", "error", err.Error())
	}
	var d LeadershipData
	if err := yaml.Unmarshal(b, &d); err != nil {
		fatal("parse embedded data failed", "file", "leadership.yaml", "error", err.Error())
	}
	return &d
}

func LoadMinistries() *MinistriesData {
	b, err := dataFS.ReadFile("ministries.yaml")
	if err != nil {
		fatal("read embedded data failed", "file", "ministries.yaml", "error", err.Error())
	}
	var d MinistriesData
	if err := yaml.Unmarshal(b, &d); err != nil {
		fatal("parse embedded data failed", "file", "ministries.yaml", "error", err.Error())
	}
	return &d
}

// fatal logs a structured startup failure and exits. The embedded YAML is
// compiled in, so a failure here is a build problem and the process cannot
// usefully continue.
func fatal(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}

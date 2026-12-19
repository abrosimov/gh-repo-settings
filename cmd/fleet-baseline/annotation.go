package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
)

const (
	levelError   = "error"
	levelWarning = "warning"
)

var (
	messageEscaper  = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	propertyEscaper = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
)

type annotation struct {
	level   string
	file    string
	title   string
	message string
	line    int
	column  int
}

// write prints a GitHub Actions workflow command; file, line and column are left out when unknown.
func (a *annotation) write(w io.Writer) error {
	properties := []string{}
	if a.file != "" {
		properties = append(properties, "file="+propertyEscaper.Replace(a.file))
		if a.line > 0 {
			properties = append(properties, "line="+strconv.Itoa(a.line))
		}
		if a.column > 0 {
			properties = append(properties, "col="+strconv.Itoa(a.column))
		}
	}
	if a.title != "" {
		properties = append(properties, "title="+propertyEscaper.Replace(a.title))
	}
	command := "::" + a.level
	if len(properties) > 0 {
		command += " " + strings.Join(properties, ",")
	}
	if _, err := fmt.Fprintf(w, "%s::%s\n", command, messageEscaper.Replace(a.message)); err != nil {
		return fmt.Errorf("writing an annotation: %w", err)
	}
	return nil
}

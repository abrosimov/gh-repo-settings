package blocked

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	NoneFound = "No blocked pipelines"

	hoursPerDay = 24
)

var cellEscaper = strings.NewReplacer(`\`, `\\`, "|", `\|`, "[", `\[`, "]", `\]`, "\r", " ", "\n", " ")

// Render writes the findings as one Markdown table, ordered by kind and repository, with each age
// measured to now; or the single line NoneFound.
func Render(w io.Writer, findings []Finding, now time.Time) error {
	if len(findings) == 0 {
		if _, err := io.WriteString(w, NoneFound+"\n"); err != nil {
			return fmt.Errorf("writing the report: %w", err)
		}
		return nil
	}
	sorted := slices.Clone(findings)
	slices.SortStableFunc(sorted, func(a, b Finding) int { return compareFindings(&a, &b) })
	rows := []string{"| Kind | Repository | Where | Who | Since |", "|---|---|---|---|---|"}
	for i := range sorted {
		f := &sorted[i]
		rows = append(rows, "| "+strings.Join([]string{
			string(f.Kind), escape(f.Repository), where(f), escape(f.Who), age(now.Sub(f.Since)),
		}, " | ")+" |")
	}
	if _, err := io.WriteString(w, strings.Join(rows, "\n")+"\n"); err != nil {
		return fmt.Errorf("writing the report: %w", err)
	}
	return nil
}

func where(f *Finding) string {
	text := escape(f.Place)
	if f.Name != "" {
		text += " · " + escape(f.Name)
	}
	if f.Link == "" {
		return text
	}
	return "[" + text + "](" + f.Link + ")"
}

func escape(text string) string {
	return cellEscaper.Replace(text)
}

func age(d time.Duration) string {
	d = max(d, 0).Truncate(time.Minute)
	days := int(d / (hoursPerDay * time.Hour))
	hours := int(d % (hoursPerDay * time.Hour) / time.Hour)
	minutes := int(d % time.Hour / time.Minute)
	switch {
	case days > 0:
		return strconv.Itoa(days) + "d " + strconv.Itoa(hours) + "h"
	case hours > 0:
		return strconv.Itoa(hours) + "h " + strconv.Itoa(minutes) + "m"
	default:
		return strconv.Itoa(minutes) + "m"
	}
}

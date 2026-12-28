package session

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxLabels     = 16
	maxLabelValue = 200 // characters
)

var labelKey = regexp.MustCompile(`^[a-z0-9_.-]{1,40}$`)

// checkLabels reports what is wrong with an application's labels (RFC 0007).
// No message repeats a value.
func checkLabels(labels map[string]string) error {
	if len(labels) > maxLabels {
		return fmt.Errorf("labels: %d given, at most %d are allowed", len(labels), maxLabels)
	}
	for k, v := range labels {
		if !labelKey.MatchString(k) {
			return errors.New("labels: a key is 1 to 40 lowercase letters, digits, '_', '.' or '-'")
		}
		if v == "" || !utf8.ValidString(v) || utf8.RuneCountInString(v) > maxLabelValue || strings.ContainsFunc(v, unicode.IsControl) {
			return fmt.Errorf("labels: the value of %s must be 1 to %d characters of text on one line", k, maxLabelValue)
		}
	}
	return nil
}

package sessionconfig

import (
	"fmt"
	"strings"
	"unicode"
)

// MaxIssueLabelLength is the longest issue_label accepted.
const MaxIssueLabelLength = 50

// ValidateIssueLabel checks an issue_label value: empty (off), or at most
// MaxIssueLabelLength characters with no whitespace and no comma.
func ValidateIssueLabel(label string) error {
	if len([]rune(label)) > MaxIssueLabelLength {
		return fmt.Errorf("at most %d characters, got %d", MaxIssueLabelLength, len([]rune(label)))
	}
	if strings.ContainsFunc(label, func(r rune) bool { return unicode.IsSpace(r) || r == ',' }) {
		return fmt.Errorf("%q: no whitespace or comma", label)
	}
	return nil
}

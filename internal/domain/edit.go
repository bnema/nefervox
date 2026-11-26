package domain

// Edit returns how to turn typed into target with the only edits a virtual
// keyboard can do at the end of a field: delete backspaces runes, then type insert.
// Combining marks count as separate runes, not as part of a grapheme cluster.
// Invalid UTF-8 bytes are treated as Unicode replacement runes.
func Edit(typed, target string) (backspaces int, insert string) {
	typedRunes, targetRunes := []rune(typed), []rune(target)
	prefix := 0
	for prefix < len(typedRunes) && prefix < len(targetRunes) && typedRunes[prefix] == targetRunes[prefix] {
		prefix++
	}
	return len(typedRunes) - prefix, string(targetRunes[prefix:])
}

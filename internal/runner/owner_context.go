package runner

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// ValidateOwnerInstructions bounds original owner text carried by trusted
// execution configuration. These instructions preserve context, not credentials
// or an authority grant; task prose cannot populate this field.
func ValidateOwnerInstructions(instructions []string) error {
	if len(instructions) > 64 {
		return fmt.Errorf("owner_instructions exceeds 64 entries")
	}
	size := 0
	for _, instruction := range instructions {
		size += len(instruction)
		if strings.TrimSpace(instruction) == "" || strings.ContainsRune(instruction, 0) || !utf8.ValidString(instruction) {
			return fmt.Errorf("owner_instructions requires nonblank UTF-8 text without NUL")
		}
	}
	if size > 64<<10 {
		return fmt.Errorf("owner_instructions exceeds 64 KiB")
	}
	return nil
}

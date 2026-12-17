package auth

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
)

var validRoles = map[string]bool{"viewer": true, "operator": true, "admin": true}

// LoadStaticTokensFile reads operator tokens from a file with one entry per
// line in the form:
//
//	<operator-id>:<role>[,<role>...]:<token>
//
// Blank lines and lines starting with '#' are ignored.
func LoadStaticTokensFile(path string) ([]StaticToken, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open operator tokens file: %w", err)
	}
	defer f.Close()
	return ParseStaticTokens(f)
}

// ParseStaticTokens parses the operator tokens file format.
func ParseStaticTokens(r io.Reader) ([]StaticToken, error) {
	scanner := bufio.NewScanner(r)
	tokens := make([]StaticToken, 0)
	seenTokens := map[string]bool{}
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			return nil, fmt.Errorf("operator tokens line %d: expected <operator-id>:<roles>:<token>", lineNo)
		}
		operatorID := strings.TrimSpace(parts[0])
		token := strings.TrimSpace(parts[2])
		if operatorID == "" {
			return nil, fmt.Errorf("operator tokens line %d: operator id is empty", lineNo)
		}
		if len(token) < 16 {
			return nil, fmt.Errorf("operator tokens line %d: token must be at least 16 characters", lineNo)
		}
		if seenTokens[token] {
			return nil, fmt.Errorf("operator tokens line %d: duplicate token", lineNo)
		}
		seenTokens[token] = true
		roles := make([]string, 0)
		for _, role := range strings.Split(parts[1], ",") {
			role = strings.ToLower(strings.TrimSpace(role))
			if role == "" {
				continue
			}
			if !validRoles[role] {
				return nil, fmt.Errorf("operator tokens line %d: unknown role %q", lineNo, role)
			}
			roles = append(roles, role)
		}
		if len(roles) == 0 {
			return nil, fmt.Errorf("operator tokens line %d: at least one role is required", lineNo)
		}
		tokens = append(tokens, StaticToken{OperatorID: operatorID, Roles: roles, Token: token})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read operator tokens: %w", err)
	}
	return tokens, nil
}

package core

import "strings"

// mergeMarkdownSections applies non-overlapping level-two section edits from
// proposed onto current. Ambiguous headings or edits to the same section fail
// closed; callers preserve the proposal as a conflict.
func MergeMarkdownSections(base, current, proposed string) (string, bool) {
	baseSections, baseOrder, ok := splitMarkdownSections(base)
	if !ok {
		return "", false
	}
	currentSections, currentOrder, ok := splitMarkdownSections(current)
	if !ok {
		return "", false
	}
	proposedSections, proposedOrder, ok := splitMarkdownSections(proposed)
	if !ok {
		return "", false
	}

	// Reordering is structural; don't guess how two independently reordered
	// documents should combine.
	baseOrderChanged := !sameStrings(baseOrder, currentOrder)
	proposedOrderChanged := !sameStrings(baseOrder, proposedOrder)
	if baseOrderChanged && proposedOrderChanged && !sameStrings(currentOrder, proposedOrder) {
		return "", false
	}
	order := currentOrder
	if !baseOrderChanged && proposedOrderChanged {
		order = proposedOrder
	}

	keys := map[string]bool{"": true}
	for key := range baseSections {
		keys[key] = true
	}
	for key := range currentSections {
		keys[key] = true
	}
	for key := range proposedSections {
		keys[key] = true
	}
	merged := make(map[string]string, len(keys))
	for key := range keys {
		b, bok := baseSections[key]
		c, cok := currentSections[key]
		p, pok := proposedSections[key]
		localChanged := bok != pok || b != p
		remoteChanged := bok != cok || b != c
		switch {
		case !localChanged:
			if cok {
				merged[key] = c
			}
		case !remoteChanged || (cok == pok && c == p):
			if pok {
				merged[key] = p
			}
		default:
			return "", false
		}
	}
	for _, key := range proposedOrder {
		if !containsString(order, key) && merged[key] != "" {
			order = append(order, key)
		}
	}
	for _, key := range currentOrder {
		if !containsString(order, key) && merged[key] != "" {
			order = append(order, key)
		}
	}

	var out strings.Builder
	last := ""
	if preamble := merged[""]; preamble != "" {
		out.WriteString(preamble)
		last = preamble
	}
	for _, heading := range order {
		section, exists := merged[heading]
		if !exists {
			continue
		}
		if out.Len() > 0 && !strings.HasSuffix(last, "\n\n") {
			if strings.HasSuffix(last, "\n") {
				out.WriteByte('\n')
			} else {
				out.WriteString("\n\n")
			}
		}
		out.WriteString(section)
		last = section
	}
	return out.String(), true
}

func splitMarkdownSections(body string) (map[string]string, []string, bool) {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")
	sections := map[string]string{}
	order := []string{}
	current := ""
	var content []string
	fenced := false
	seen := map[string]bool{}
	flush := func() {
		if seen[current] {
			return
		}
		seen[current] = true
		sections[current] = strings.Join(content, "\n")
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(trimmed, "## ") && !strings.HasPrefix(trimmed, "### ") {
			if seen[current] {
				return nil, nil, false
			}
			flush()
			current = strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			if current == "" || seen[current] {
				return nil, nil, false
			}
			order = append(order, current)
			content = []string{line}
			continue
		}
		content = append(content, line)
	}
	if seen[current] {
		return nil, nil, false
	}
	flush()
	return sections, order, true
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsString(items []string, item string) bool {
	for _, value := range items {
		if value == item {
			return true
		}
	}
	return false
}

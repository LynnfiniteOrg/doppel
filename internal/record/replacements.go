package record

import "strings"

type replacements struct {
	root  rule
	start [256]bool
}

type rule struct {
	prefix string
	value  *string
	next   map[byte]*rule
}

func (r *replacements) add(from, to string) {
	if from != "" {
		r.start[from[0]] = true
	}
	node := &r.root
	for from != "" {
		key := from[0]
		child := node.next[key]
		if child == nil {
			if node.next == nil {
				node.next = make(map[byte]*rule)
			}
			node.next[key] = &rule{prefix: from, value: &to}
			return
		}
		i := 1
		for i < len(child.prefix) && i < len(from) && child.prefix[i] == from[i] {
			i++
		}
		if i < len(child.prefix) {
			parent := &rule{prefix: from[:i], next: map[byte]*rule{child.prefix[i]: child}}
			child.prefix = child.prefix[i:]
			node.next[key] = parent
		}
		node = node.next[key]
		from = from[i:]
	}
	if node.value == nil {
		node.value = &to
	}
}

func (r *replacements) Replace(s string) string {
	var out strings.Builder
	last := 0
	for i := 0; i < len(s); {
		if !r.start[s[i]] && r.root.value == nil {
			i++
			continue
		}
		value, end := r.root.value, i
		node := &r.root
		for j := i; j < len(s); {
			node = node.next[s[j]]
			if node == nil || !strings.HasPrefix(s[j:], node.prefix) {
				break
			}
			j += len(node.prefix)
			if node.value != nil {
				value, end = node.value, j
			}
		}
		if value != nil {
			out.WriteString(s[last:i])
			out.WriteString(*value)
			last = end
		}
		i = max(i+1, end)
	}
	if last == 0 && r.root.value == nil {
		return s
	}
	out.WriteString(s[last:])
	if r.root.value != nil {
		out.WriteString(*r.root.value)
	}
	return out.String()
}

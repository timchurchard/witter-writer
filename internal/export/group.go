package export

// Group is a heading, a paragraph, or a run of list items of one kind.
type Group struct {
	Kind  Kind
	Level int
	Items []Block
}

// Groups collects consecutive bullets, or consecutive numbered items, into one
// list each. Every other block is a group of its own.
func Groups(blocks []Block) []Group {
	var out []Group
	for _, b := range blocks {
		if (b.Kind == Bullet || b.Kind == Numbered) && len(out) > 0 && out[len(out)-1].Kind == b.Kind {
			out[len(out)-1].Items = append(out[len(out)-1].Items, b)
			continue
		}
		out = append(out, Group{Kind: b.Kind, Level: b.Level, Items: []Block{b}})
	}
	return out
}

// Glyph is the checkbox shown before a todo item, as in the app.
func Glyph(b Block) string {
	switch {
	case !b.Todo:
		return ""
	case b.Done:
		return "☑ "
	}
	return "☐ "
}

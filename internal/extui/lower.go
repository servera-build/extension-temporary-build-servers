package extui

// lowerings say a newer kind of block in older ones, by its level: every kind above level 1 has a function
// here and a test, so that an app which is not up to date shows the same in a plainer way. An entry
// returns blocks of a lower level, which are lowered again until the app can draw them.
var lowerings = map[string]struct {
	level int
	to    func(ViewBlock) []ViewBlock
}{}

func lower(b ViewBlock, level int) []ViewBlock {
	l, ok := lowerings[b.Kind]
	if !ok || l.level <= max(level, 1) {
		return []ViewBlock{b}
	}
	var out []ViewBlock
	for _, older := range l.to(b) {
		out = append(out, lower(older, level)...)
	}
	return out
}

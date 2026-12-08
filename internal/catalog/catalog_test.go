package catalog

import "testing"

// A viewer's copy of a title keeps its details, credits included.
func TestViewKeepsCredits(t *testing.T) {
	m := &Movie{ID: 1, Title: "Elf", Cast: []Person{{Name: "Will Ferrell", Role: "Buddy"}},
		Directors: []string{"Jon Favreau"}, Writers: []string{"David Berenbaum"}}
	v := m.View()
	if len(v.Cast) != 1 || v.Cast[0].Name != "Will Ferrell" || len(v.Directors) != 1 || len(v.Writers) != 1 {
		t.Errorf("view lost the credits: %+v %v %v", v.Cast, v.Directors, v.Writers)
	}
}

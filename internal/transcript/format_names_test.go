package transcript

import "testing"

// TestResolveLeavesNamesAlone: resolving never writes into the names it
// was given, also when their maps are empty rather than nil (as JSON with
// "speakers": {} decodes).
func TestResolveLeavesNamesAlone(t *testing.T) {
	n := Names{Speakers: map[int]string{}, MeSpeakers: map[int]string{}, Meta: map[string]SpeakerMeta{
		"them:1": {PersonID: "p1"}, "me:2": {PersonID: "p2"},
	}}
	out := n.Resolve(func(id string) (string, bool) { return "Person " + id, true })
	if out.Speakers[1] != "Person p1" || out.MeSpeakers[2] != "Person p2" {
		t.Fatalf("not resolved: %+v", out)
	}
	if len(n.Speakers) != 0 || len(n.MeSpeakers) != 0 {
		t.Fatalf("Resolve wrote into its input: %+v", n)
	}
	c := out.Clone()
	c.Speakers[1] = "x"
	if out.Speakers[1] != "Person p1" {
		t.Fatal("Clone shares a map")
	}
}

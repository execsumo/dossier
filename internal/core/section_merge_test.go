package core

import "testing"

func TestMergeMarkdownSections(t *testing.T) {
	base := "# Topic\n\n## Situation\nbase situation\n\n## Findings\nbase findings\n"
	current := "# Topic\n\n## Situation\nremote situation\n\n## Findings\nbase findings\n"
	proposed := "# Topic\n\n## Situation\nbase situation\n\n## Findings\nlocal findings\n"
	got, ok := MergeMarkdownSections(base, current, proposed)
	if !ok || got != "# Topic\n\n## Situation\nremote situation\n\n## Findings\nlocal findings\n" {
		t.Fatalf("disjoint section merge = %q, %v", got, ok)
	}

	if _, ok := MergeMarkdownSections(base, current, "# Topic\n\n## Situation\nlocal situation\n\n## Findings\nbase findings\n"); ok {
		t.Fatal("overlapping section edits should conflict")
	}
	if _, ok := MergeMarkdownSections(base, current, base+"\n## Situation\nambiguous\n"); ok {
		t.Fatal("duplicate headings should conflict")
	}
}

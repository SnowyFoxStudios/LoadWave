// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package httpapi

import (
	"testing"

	"github.com/SnowyFoxStudios/LoadWave/internal/scenario"
)

// Opening a file in the builder and saving it again must not drop a
// threshold's selector, which would silently widen it to every request.
func TestDraftKeepsThresholdTags(t *testing.T) {
	t.Parallel()

	cfg, err := scenario.Parse([]byte(`
load: { executor: constant-vus, vus: 1, duration: 1s }
thresholds:
  - { metric: http_req_duration, stat: p95, op: "<", value: 300, tags: { name: "PATCH /docs/{id}" } }
  - { metric: http_req_failed, stat: rate, op: "<", value: 0.01 }
`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	d := draftFromConfig(cfg)
	scoped := d.Thresholds[0].Tags
	if len(scoped) != 1 || scoped[0].Key != "name" || scoped[0].Value != "PATCH /docs/{id}" {
		t.Errorf("scoped threshold tags = %+v", scoped)
	}
	// Never nil: the builder iterates it.
	if d.Thresholds[1].Tags == nil {
		t.Error("an unscoped threshold must carry an empty tag list, not null")
	}
}

// The builder's stop-on-failure toggle reflects the file it opened.
func TestDraftCarriesStopOnThresholdFailure(t *testing.T) {
	t.Parallel()

	for _, on := range []bool{false, true} {
		cfg := &scenario.Config{StopOnThresholdFailure: on}
		if got := draftFromConfig(cfg).StopOnThresholdFailure; got != on {
			t.Errorf("stopOnThresholdFailure %v became %v in the draft", on, got)
		}
	}
}

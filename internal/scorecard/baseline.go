package scorecard

import (
	"strings"

	"github.com/sarkar-ai-taken/harsh-edge-testbed/internal/collector"
)

// Expected is what a fault-free run produced: the baseline a faulted run is
// compared with.
type Expected struct {
	// Items is the expected hash per item, from the first usable record of
	// the item whatever its model version.
	Items map[string]string `json:"items"`
	// ByVersion is the expected hash per model version and item, from the
	// records that carry a model_version.
	ByVersion map[string]map[string]string `json:"by_version,omitempty"`
	// ModelSHA256 is the checksum of the model file per model version.
	ModelSHA256 map[string]string `json:"model_sha256,omitempty"`
	// Nodes is the node that produced each item.
	Nodes map[string]string `json:"nodes,omitempty"`
	// Order is the position of each item among the records given: 0 for the
	// item whose first record comes first, and so on.
	Order map[string]int `json:"order,omitempty"`
}

// ExpectedFromRecords builds the baseline from the records of a fault-free
// run. Records of several fault-free runs, one per model version, can be
// passed together. The rules:
//
//   - A record that carries an error is skipped.
//   - The first record seen for an item, or for an (item, model_version)
//     pair, wins; later ones are ignored.
//   - model_sha256 on a record gives the checksum for its model_version.
//   - Model versions are stored under one spelling ("v2" for "v2", "V2" and
//     "2"), so two spellings of a version cannot give two entries.
//   - The order of the items is the order of their first records as given,
//     which for the records of a run is the order of arrival.
//   - An update record ("update:<version>") is not an item. Its output_hash
//     is the checksum of the model file loaded, so it gives the checksum for
//     <version> when no record has given one yet.
func ExpectedFromRecords(recs []collector.Record) Expected {
	e := Expected{Items: map[string]string{}, ByVersion: map[string]map[string]string{}, ModelSHA256: map[string]string{}, Nodes: map[string]string{}, Order: map[string]int{}}
	var updates []collector.Record
	for _, r := range recs {
		if r.Error != "" {
			continue
		}
		if strings.HasPrefix(r.Item, UpdatePrefix) {
			updates = append(updates, r)
			continue
		}
		version := canon(r.ModelVersion)
		if r.ModelSHA256 != "" {
			if _, ok := e.ModelSHA256[version]; !ok {
				e.ModelSHA256[version] = r.ModelSHA256
			}
		}
		if _, ok := e.Items[r.Item]; !ok {
			e.Order[r.Item] = len(e.Items)
			e.Items[r.Item] = r.OutputHash
			if r.Node != "" {
				e.Nodes[r.Item] = r.Node
			}
		}
		if r.ModelVersion == "" {
			continue
		}
		m := e.ByVersion[version]
		if m == nil {
			m = map[string]string{}
			e.ByVersion[version] = m
		}
		if _, ok := m[r.Item]; !ok {
			m[r.Item] = r.OutputHash
		}
	}
	for _, r := range updates {
		v := canon(strings.TrimPrefix(r.Item, UpdatePrefix))
		if _, ok := e.ModelSHA256[v]; !ok {
			e.ModelSHA256[v] = r.OutputHash
		}
	}
	return e
}

// Fill copies the baseline into the fields of an Input.
func (e Expected) Fill(in *Input) {
	in.Baseline = e.Items
	in.BaselineByVersion = e.ByVersion
	in.ModelChecksums = e.ModelSHA256
	in.ItemNodes = e.Nodes
	in.ItemOrder = e.Order
}

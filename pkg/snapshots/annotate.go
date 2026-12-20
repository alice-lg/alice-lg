package snapshots

import (
	"strconv"

	"github.com/alice-lg/alice-lg/pkg/api"
	"github.com/alice-lg/alice-lg/pkg/config"
)

// RPKI validation states
const (
	rpkiValid      = "valid"
	rpkiInvalid    = "invalid"
	rpkiUnknown    = "unknown"
	rpkiNotChecked = "not_checked"
)

// rpkiState gets the validation state from the large communities
// as configured for the client. It is empty if there is none.
func rpkiState(rpki config.RpkiConfig, communities api.Communities) string {
	if !rpki.Enabled {
		return ""
	}
	for _, com := range communities {
		if len(com) != 3 {
			continue
		}
		for _, s := range []struct {
			state   string
			matches [][]string
		}{
			{rpkiValid, rpki.Valid},
			{rpkiUnknown, rpki.Unknown},
			{rpkiNotChecked, rpki.NotChecked},
			{rpkiInvalid, rpki.Invalid},
		} {
			for _, match := range s.matches {
				if matchRpkiCommunity(com, match) {
					return s.state
				}
			}
		}
	}
	return ""
}

// matchRpkiCommunity matches a community with a config value, where
// the last part might be a range: 65000, 1000, 4, *
func matchRpkiCommunity(com api.Community, match []string) bool {
	if len(match) < 3 ||
		strconv.Itoa(com[0]) != match[0] ||
		strconv.Itoa(com[1]) != match[1] {
		return false
	}
	if len(match) == 3 {
		return strconv.Itoa(com[2]) == match[2]
	}
	start, err := strconv.Atoi(match[2])
	if err != nil || com[2] < start {
		return false
	}
	if match[3] == "*" {
		return true
	}
	end, err := strconv.Atoi(match[3])
	return err == nil && com[2] <= end
}

// rejectReasons gets the labels of all reject reasons
func rejectReasons(
	reasons api.BGPCommunityMap,
	communities api.Communities,
) []string {
	labels := []string{}
	for _, com := range communities {
		if label, err := reasons.Lookup(com.String()); err == nil {
			labels = append(labels, label)
		}
	}
	return labels
}

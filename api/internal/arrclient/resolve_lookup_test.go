// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package arrclient

import (
	"errors"
	"testing"

	"github.com/lusoris/SnatchArr/api/internal/domain"
)

// TestLookupPathSkipIsExplicit separates the intentional Whisparr v2 skip from an empty path:
// only the skip sentinel may end without a request, normal kinds must yield a path.
func TestLookupPathSkipIsExplicit(t *testing.T) {
	t.Parallel()

	path, err := lookupPath(domain.KindWhisparrV2, 0, 123)
	if path != "" || !errors.Is(err, errSkipLookup) {
		t.Errorf("whisparr v2 = %q, %v; want empty path and errSkipLookup", path, err)
	}

	if _, err := lookupPath(domain.KindWhisparrV2, 123, 0); !errors.Is(err, domain.ErrInvalid) || errors.Is(err, errSkipLookup) {
		t.Errorf("whisparr v2 without id: err = %v, want ErrInvalid and not a skip", err)
	}

	for _, kind := range []domain.AppKind{domain.KindSonarr, domain.KindRadarr, domain.KindWhisparrV3} {
		path, err := lookupPath(kind, 123, 123)
		if path == "" || err != nil {
			t.Errorf("%s = %q, %v; want a lookup path", kind, path, err)
		}
	}
}

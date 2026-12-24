// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package arrclient

import (
	"context"
	"errors"
	"fmt"

	"github.com/lusoris/SnatchArr/api/internal/domain"
)

// Resolver finds the library entity an external id refers to: a Radarr or Whisparr v3 movie by
// TMDB id or a Sonarr series by TVDB id. found is false when the instance does not have it.
// Whisparr v2 is never queried: its tvdbId parameter is a TPDB id, not a TVDB id, so Seerr's
// TVDB series id has no meaning there and an equal number would link an unrelated entity.
type Resolver interface {
	EntityByExternalID(ctx context.Context, kind domain.AppKind, baseURL, apiKey string, tmdbID, tvdbID int) (id int64, found bool, err error)
}

type idOnly struct {
	ID int64 `json:"id"`
}

// EntityByExternalID implements Resolver with the *arr lookup filters
// (`GET movie?tmdbId=` and `GET series?tvdbId=`), which return the library entry only.
func (p *GoenvoyProber) EntityByExternalID(ctx context.Context, kind domain.AppKind, baseURL, apiKey string, tmdbID, tvdbID int) (int64, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, p.opts.Timeout)
	defer cancel()
	path, err := lookupPath(kind, tmdbID, tvdbID)
	if errors.Is(err, errSkipLookup) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if path == "" {
		return 0, false, fmt.Errorf("%w: empty lookup path for %s", domain.ErrInvalid, kind)
	}
	c, err := p.opts.Base(baseURL, apiKey)
	if err != nil {
		return 0, false, fmt.Errorf("arrclient: %w", err)
	}
	var list []idOnly
	if err := c.Get(ctx, path, &list); err != nil {
		return 0, false, fmt.Errorf("%w: %w", domain.ErrUnreachable, err)
	}
	if len(list) == 0 || list[0].ID == 0 {
		return 0, false, nil
	}
	return list[0].ID, true, nil
}

// errSkipLookup marks a kind that is intentionally never queried.
var errSkipLookup = errors.New("arrclient: lookup intentionally skipped")

func lookupPath(kind domain.AppKind, tmdbID, tvdbID int) (string, error) {
	switch kind {
	case domain.KindRadarr, domain.KindWhisparrV3:
		if tmdbID <= 0 {
			return "", fmt.Errorf("%w: a TMDB id is required for %s", domain.ErrInvalid, kind)
		}
		return fmt.Sprintf("/api/v3/movie?tmdbId=%d", tmdbID), nil
	case domain.KindWhisparrV2:
		if tvdbID <= 0 {
			return "", fmt.Errorf("%w: missing series identifier for %s", domain.ErrInvalid, kind)
		}
		// Whisparr v2 uses TPDB site IDs even though its parameter is named tvdbId.
		return "", errSkipLookup
	case domain.KindSonarr:
		if tvdbID <= 0 {
			return "", fmt.Errorf("%w: a TVDB id is required for %s", domain.ErrInvalid, kind)
		}
		return fmt.Sprintf("/api/v3/series?tvdbId=%d", tvdbID), nil
	case domain.KindLidarr, domain.KindReadarr, domain.KindStash:
		return "", fmt.Errorf("%w: %s has no TMDB/TVDB lookup", domain.ErrInvalid, kind)
	default:
		return "", fmt.Errorf("%w: unsupported kind %q", domain.ErrInvalid, kind)
	}
}

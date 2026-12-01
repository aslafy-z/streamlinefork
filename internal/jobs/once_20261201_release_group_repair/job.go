// Package once_20261201_release_group_repair is a once job (see
// jobsstate.RegisterOnce) that settles the release group of every movie and
// episode file.
package once_20261201_release_group_repair

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediaevent"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/scheduler"
)

// Name is the package's name without its once_ prefix, hyphenated like every
// job name.
const Name = "20261201-release-group-repair"

// New returns the job over client.
func New(client *ent.Client) scheduler.JobFunc {
	return func(ctx context.Context) error {
		r, err := repair(ctx, client)
		slog.InfoContext(ctx, "release groups repaired",
			"set", r.Set, "cleared", r.Cleared)
		return err
	}
}

// importSlack covers the gap between a file row and its record's import stamp.
const importSlack = time.Minute

// count is what one run of the job wrote.
type count struct {
	Set     int // rows given the group of their release
	Cleared int // rows left with no group
}

// repair settles the release group of every movie and episode file:
//
//  1. A file keeps its group when the source or codec tag parsed beside it, or
//     a release grabbed for the same title, vouches for it.
//  2. Any other file takes the group of the release it came from (the
//     completed record whose grab-to-import span holds the row's creation,
//     source auto only), and none when that is not known.
//
// The vouched group wins over the release: an indexer can cut a record's title
// short, and the cut title states a group that does not exist.
//
// A run stopped midway is picked up by the next: each file is one write, and
// a file already settled reads as settled.
func repair(
	ctx context.Context,
	client *ent.Client,
) (count, error) {
	var out count
	files, err := client.MediaFile.Query().
		Where(mediafile.Or(mediafile.HasMovie(), mediafile.HasEpisode())).
		WithMovie().
		WithEpisode().
		All(ctx)
	if err != nil {
		return out, fmt.Errorf("list video files: %w", err)
	}
	if len(files) == 0 {
		return out, nil
	}
	releases, err := readOwnerReleases(ctx, client)
	if err != nil {
		return out, err
	}

	for i, f := range files {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		scheduler.Progress(ctx, i, len(files))
		var known ownerRelease
		switch {
		case f.Edges.Movie != nil:
			known = releases.movies[f.Edges.Movie.ID]
		case f.Edges.Episode != nil:
			known = releases.episodes[f.Edges.Episode.ID]
		}
		want := ""
		switch {
		case f.ReleaseGroup != "" &&
			(f.ParsedSource != "" || f.ParsedCodec != "" ||
				known.states(f.ReleaseGroup)):
			want = f.ReleaseGroup
		case f.Source == mediafile.SourceAuto:
			want = importedGroup(f.CreateTime, known.completed)
		}
		if want == f.ReleaseGroup {
			continue
		}
		upd := client.MediaFile.UpdateOneID(f.ID)
		if want == "" {
			upd = upd.ClearReleaseGroup()
			out.Cleared++
		} else {
			upd = upd.SetReleaseGroup(want)
			out.Set++
		}
		if err := upd.Exec(ctx); err != nil {
			return out, fmt.Errorf(
				"write release group of media_file %d: %w", f.ID, err,
			)
		}
	}
	return out, nil
}

// ownerRelease is the download history of one movie or episode.
type ownerRelease struct {
	completed []*ent.DownloadRecord // records that ended in an import
	groups    map[string]struct{}   // lower-cased groups of every grabbed release
}

func (o ownerRelease) states(group string) bool {
	_, ok := o.groups[strings.ToLower(group)]
	return ok
}

type ownerReleases struct {
	movies, episodes map[uint32]ownerRelease
}

// readOwnerReleases files every download record and grabbed event under the
// movie or episodes it was for.
func readOwnerReleases(
	ctx context.Context,
	client *ent.Client,
) (ownerReleases, error) {
	out := ownerReleases{
		movies:   map[uint32]ownerRelease{},
		episodes: map[uint32]ownerRelease{},
	}
	add := func(
		into map[uint32]ownerRelease,
		id uint32,
		title string,
		rec *ent.DownloadRecord,
	) {
		o := into[id]
		if o.groups == nil {
			o.groups = map[string]struct{}{}
		}
		if g := library.Parse(title).Group; g != "" {
			o.groups[strings.ToLower(g)] = struct{}{}
		}
		if rec != nil {
			o.completed = append(o.completed, rec)
		}
		into[id] = o
	}

	recs, err := client.DownloadRecord.Query().
		WithMovie().
		WithAnchorEpisode().
		WithEpisodes().
		All(ctx)
	if err != nil {
		return out, fmt.Errorf("list download records: %w", err)
	}
	for _, r := range recs {
		var done *ent.DownloadRecord
		if r.Status == downloadrecord.StatusCompleted && r.ImportedAt != nil {
			done = r
		}
		if m := r.Edges.Movie; m != nil {
			add(out.movies, m.ID, r.Title, done)
		}
		linked := map[uint32]struct{}{}
		if e := r.Edges.AnchorEpisode; e != nil {
			linked[e.ID] = struct{}{}
		}
		for _, e := range r.Edges.Episodes {
			linked[e.ID] = struct{}{}
		}
		for id := range linked {
			add(out.episodes, id, r.Title, done)
		}
	}

	events, err := client.MediaEvent.Query().
		Where(mediaevent.TypeEQ(mediaevent.TypeGrabbed)).
		WithMovie().
		WithEpisode().
		All(ctx)
	if err != nil {
		return out, fmt.Errorf("list grabbed events: %w", err)
	}
	for _, e := range events {
		title, _ := e.Payload["release_title"].(string)
		if title == "" {
			continue
		}
		if m := e.Edges.Movie; m != nil {
			add(out.movies, m.ID, title, nil)
		}
		if ep := e.Edges.Episode; ep != nil {
			add(out.episodes, ep.ID, title, nil)
		}
	}
	return out, nil
}

// importedGroup returns the group of the release whose grab-to-import span
// holds created, or "" when none or several groups do.
func importedGroup(
	created time.Time,
	recs []*ent.DownloadRecord,
) string {
	group := ""
	for _, r := range recs {
		if created.Before(r.CreateTime) ||
			created.After(r.ImportedAt.Add(importSlack)) {
			continue
		}
		g := library.Parse(r.Title).Group
		if g == "" {
			continue
		}
		if group != "" && g != group {
			return ""
		}
		group = g
	}
	return group
}

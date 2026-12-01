package once_20261201_release_group_repair

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediaevent"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/internal/db"
)

var _ = Describe(
	"20261201_release_group_repair",
	Label("integration", "jobs"),
	func() {
		var (
			ctx    context.Context
			client *ent.Client
			season *ent.Season
			grab   = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
			inSpan = grab.Add(30 * time.Minute)
			paths  int
		)

		BeforeEach(func() {
			ctx = context.Background()
			var err error
			client, err = db.Open(ctx, ":memory:")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() { client.Close() })
			show := client.TVShow.Create().
				SetTitle("Example Show").SetYear(2020).SetTvdbID(22).SaveX(ctx)
			season = client.Season.Create().
				SetNumber(2).SetTvShow(show).SaveX(ctx)
		})

		episode := func(number uint16) *ent.Episode {
			GinkgoHelper()
			return client.Episode.Create().
				SetNumber(number).SetSeason(season).SaveX(ctx)
		}

		record := func(
			title string,
			status downloadrecord.Status,
			eps ...*ent.Episode,
		) {
			GinkgoHelper()
			c := client.DownloadRecord.Create().
				SetTitle(title).
				SetStatus(status).
				SetCreateTime(grab).
				SetAnchorEpisode(eps[0]).
				AddEpisodes(eps...)
			if status == downloadrecord.StatusCompleted {
				c = c.SetImportedAt(grab.Add(time.Hour))
			}
			c.SaveX(ctx)
		}

		pack := func(title string, eps ...*ent.Episode) {
			GinkgoHelper()
			record(title, downloadrecord.StatusCompleted, eps...)
		}

		type row struct {
			source       mediafile.Source
			group        string
			parsedSource string
			parsedCodec  string
			created      time.Time
			episode      *ent.Episode
			movie        *ent.Movie
		}

		file := func(r row) *ent.MediaFile {
			GinkgoHelper()
			paths++
			if r.source == "" {
				r.source = mediafile.SourceAuto
			}
			if r.created.IsZero() {
				r.created = inSpan
			}
			c := client.MediaFile.Create().
				SetPath("/library/" + string(rune('a'+paths))).
				SetSize(1).
				SetSource(r.source).
				SetCreateTime(r.created)
			if r.group != "" {
				c = c.SetReleaseGroup(r.group)
			}
			if r.parsedSource != "" {
				c = c.SetParsedSource(r.parsedSource)
			}
			if r.parsedCodec != "" {
				c = c.SetParsedCodec(r.parsedCodec)
			}
			if r.episode != nil {
				c = c.SetEpisode(r.episode)
			}
			if r.movie != nil {
				c = c.SetMovie(r.movie)
			}
			return c.SaveX(ctx)
		}

		group := func(f *ent.MediaFile) string {
			GinkgoHelper()
			return client.MediaFile.GetX(ctx, f.ID).ReleaseGroup
		}

		run := func() count {
			GinkgoHelper()
			r, err := repair(ctx, client)
			Expect(err).NotTo(HaveOccurred())
			return r
		}

		Describe("a group nothing vouches for", func() {
			It("is cleared on an adopted file", func() {
				f := file(row{
					source: mediafile.SourceWizard, group: "vous avec Marie",
					episode: episode(1),
				})

				Expect(run()).To(Equal(count{Cleared: 1}))
				Expect(group(f)).To(BeEmpty())
			})

			It("is cleared on an imported file whose release is not known", func() {
				f := file(row{group: "Time", episode: episode(1)})

				Expect(run()).To(Equal(count{Cleared: 1}))
				Expect(group(f)).To(BeEmpty())
			})

			It("is replaced by the group of the release the file came from", func() {
				e := episode(1)
				pack("Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP", e)
				f := file(row{group: "vous avec Marie", episode: e})

				Expect(run()).To(Equal(count{Set: 1}))
				Expect(group(f)).To(Equal("PACKGRP"))
			})
		})

		Describe("a group something vouches for", func() {
			It("is kept beside a parsed source", func() {
				f := file(row{
					source: mediafile.SourceWizard, group: "GRP",
					parsedSource: "WEB-DL", episode: episode(1),
				})

				Expect(run()).To(BeZero())
				Expect(group(f)).To(Equal("GRP"))
			})

			It("is kept beside a parsed codec", func() {
				f := file(
					row{group: "GRP", parsedCodec: "x265", episode: episode(1)},
				)

				Expect(run()).To(BeZero())
				Expect(group(f)).To(Equal("GRP"))
			})

			It("is kept when a grabbed event for its movie states it", func() {
				m := client.Movie.Create().
					SetTitle("Half-Time").SetOriginalTitle("Half-Time").
					SetYear(2001).SetTmdbID(11).SaveX(ctx)
				client.MediaEvent.Create().
					SetType(mediaevent.TypeGrabbed).
					SetPayload(map[string]any{
						"release_title": "Half-Time.2001.MULTI.1080p.BluRay.x265-realgrp",
					}).
					SetMovie(m).
					SaveX(ctx)
				f := file(row{group: "RealGrp", movie: m})

				Expect(run()).To(BeZero())
				Expect(group(f)).To(Equal("RealGrp"))
			})

			It(
				"is kept when a record for its episode states it, whatever its end",
				func() {
					e := episode(1)
					record("Example.Show.S02E01.1080p.WEB.x264-GRP",
						downloadrecord.StatusFailed, e)
					f := file(row{
						source: mediafile.SourceWizard, group: "GRP", episode: e,
					})

					Expect(run()).To(BeZero())
					Expect(group(f)).To(Equal("GRP"))
				},
			)

			// The record's title was cut short by its indexer.
			It("wins over the release the file came from", func() {
				e := episode(1)
				pack("Example.Show.S02E01.1080p.WEB.H.264-LONGGR", e)
				f := file(row{group: "LONGGROUP", parsedCodec: "H.264", episode: e})

				Expect(run()).To(BeZero())
				Expect(group(f)).To(Equal("LONGGROUP"))
			})
		})

		Describe("a file with no group", func() {
			It("takes its pack's group, like every file of that pack", func() {
				e1, e2 := episode(1), episode(2)
				pack("Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP", e1, e2)
				f1 := file(row{episode: e1})
				f2 := file(row{episode: e2, created: grab.Add(40 * time.Minute)})

				Expect(run()).To(Equal(count{Set: 2}))
				Expect(group(f1)).To(Equal("PACKGRP"))
				Expect(group(f2)).To(Equal("PACKGRP"))
			})

			It("takes its movie release's group", func() {
				m := client.Movie.Create().
					SetTitle("Half-Time").SetOriginalTitle("Half-Time").
					SetYear(2001).SetTmdbID(11).SaveX(ctx)
				client.DownloadRecord.Create().
					SetTitle("Half-Time.2001.MULTI.1080p.BluRay.x265-GRP").
					SetStatus(downloadrecord.StatusCompleted).
					SetCreateTime(grab).
					SetImportedAt(grab.Add(time.Hour)).
					SetMovie(m).
					SaveX(ctx)
				f := file(row{movie: m, created: grab.Add(time.Hour)})

				Expect(run()).To(Equal(count{Set: 1}))
				Expect(group(f)).To(Equal("GRP"))
			})

			It("stays without one when it was adopted", func() {
				e := episode(1)
				pack("Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP", e)
				f := file(row{source: mediafile.SourceWizard, episode: e})

				Expect(run()).To(BeZero())
				Expect(group(f)).To(BeEmpty())
			})

			It("stays without one when written outside the record's span", func() {
				e := episode(1)
				pack("Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP", e)
				before := file(row{episode: e, created: grab.Add(-time.Hour)})
				after := file(
					row{episode: episode(2), created: grab.Add(3 * time.Hour)},
				)

				Expect(run()).To(BeZero())
				Expect(group(before)).To(BeEmpty())
				Expect(group(after)).To(BeEmpty())
			})

			It(
				"stays without one when two releases of different groups could be its",
				func() {
					e := episode(1)
					pack("Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP", e)
					pack("Example.Show.S02E01.MULTI.1080p.WEB.x264-OTHERGRP", e)
					f := file(row{episode: e})

					Expect(run()).To(BeZero())
					Expect(group(f)).To(BeEmpty())
				},
			)

			It("stays without one when its only record did not complete", func() {
				e := episode(1)
				record("Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP",
					downloadrecord.StatusFailed, e)
				f := file(row{episode: e})

				Expect(run()).To(BeZero())
				Expect(group(f)).To(BeEmpty())
			})
		})

		It("leaves a music file alone", func() {
			artist := client.Artist.Create().
				SetMbid("art").SetName("X").SaveX(ctx)
			album := client.Album.Create().
				SetMbid("rg").SetTitle("A").SetArtist(artist).SaveX(ctx)
			track := client.Track.Create().
				SetTitle("T").SetDisc(1).SetPosition(1).SetAlbum(album).SaveX(ctx)
			f := client.MediaFile.Create().
				SetPath("/music/t.flac").SetSize(1).
				SetReleaseGroup("vous avec Marie").
				SetTrack(track).
				SaveX(ctx)

			Expect(run()).To(BeZero())
			Expect(group(f)).To(Equal("vous avec Marie"))
		})

		It("is picked up by the next run when stopped midway", func() {
			e1, e2, e3 := episode(1), episode(2), episode(3)
			pack("Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP", e1, e2)
			f1 := file(row{episode: e1})
			f2 := file(row{group: "vous avec Marie", episode: e2})
			f3 := file(
				row{source: mediafile.SourceWizard, group: "Time", episode: e3},
			)

			// Stops the run once its first write has gone through.
			stopped, stop := context.WithCancel(ctx)
			defer stop()
			client.MediaFile.Use(func(next ent.Mutator) ent.Mutator {
				return ent.MutateFunc(
					func(c context.Context, m ent.Mutation) (ent.Value, error) {
						v, err := next.Mutate(c, m)
						stop()
						return v, err
					},
				)
			})

			first, err := repair(stopped, client)
			Expect(err).To(MatchError(context.Canceled))
			Expect(first.Set + first.Cleared).To(Equal(1))

			second, err := repair(ctx, client)
			Expect(err).NotTo(HaveOccurred())
			Expect(first.Set + second.Set).To(Equal(2))
			Expect(first.Cleared + second.Cleared).To(Equal(1))
			Expect(group(f1)).To(Equal("PACKGRP"))
			Expect(group(f2)).To(Equal("PACKGRP"))
			Expect(group(f3)).To(BeEmpty())

			Expect(repair(ctx, client)).To(BeZero())
		})

		It("finds nothing left to write on a second run", func() {
			e1, e2 := episode(1), episode(2)
			pack("Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP", e1)
			file(row{episode: e1})
			file(row{source: mediafile.SourceWizard, group: "Time", episode: e2})

			Expect(run()).To(Equal(count{Set: 1, Cleared: 1}))
			Expect(run()).To(BeZero())
		})
	},
)

var _ = Describe("the job", Label("integration", "jobs"), func() {
	It("runs the repair on the client it was given", func() {
		ctx := context.Background()
		client, err := db.Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { client.Close() })

		Expect(New(client)(ctx)).To(Succeed())
	})

	It("is named after its package", func() {
		dir, err := os.Getwd()
		Expect(err).NotTo(HaveOccurred())
		Expect("once_" + strings.ReplaceAll(Name, "-", "_")).
			To(Equal(filepath.Base(dir)))
	})
})

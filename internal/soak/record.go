//go:build linux

package soak

import (
	"context"
	"fmt"
	"image"
	"net/http"
	"os"
	"time"

	"browser/engine"
	"browser/internal/perfbench"
	"browser/netload"
	"browser/platform"
)

// Record records site into dir/<name>.zip with our engine: loads goes
// through the recording server live (the last response wins), the next
// ones fill only what is missing. Each load waits for the page to settle
// and scrolls down, so lazy content is fetched. Be polite: a few loads
// per site, once.
func Record(ctx context.Context, archiveDir, caDir string, site perfbench.Site, loads int, logf func(string, ...any)) error {
	path := perfbench.ArchivePath(archiveDir, site.Name)
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s exists (soak never overwrites an archive)", path)
	}
	ca, err := perfbench.LoadOrCreateCA(caDir)
	if err != nil {
		return err
	}
	a := &perfbench.Archive{Site: site.Name, URL: site.URL, Recorded: time.Now()}
	srv, err := perfbench.NewServer(a, ca)
	if err != nil {
		return err
	}
	defer srv.Close()
	client, err := ReplayClient(ReplayInfo{TLSAddr: srv.TLSAddr(), HTTPAddr: srv.HTTPAddr(), CADir: caDir})
	if err != nil {
		return err
	}
	loads = max(1, min(loads, 5))
	for i := 0; i < loads && ctx.Err() == nil; i++ {
		mode := perfbench.ModeFill
		if i == 0 {
			mode = perfbench.ModeLive
		}
		srv.SetMode(mode, "ours")
		n0 := a.Len()
		recordLoad(ctx, client, site.URL)
		st := srv.ResetStats()
		logf("%s: load %d: %d requests, %d new responses (%d MB total)", site.Name, i+1, st.Requests, a.Len()-n0, a.Bytes()>>20)
	}
	if a.Len() == 0 {
		return fmt.Errorf("%s: nothing recorded", site.Name)
	}
	if err := a.Save(path); err != nil {
		return err
	}
	logf("%s: saved %s (%d entries)", site.Name, path, a.Len())
	return nil
}

func recordLoad(ctx context.Context, client *http.Client, u string) {
	l := netload.NewLoader()
	l.Client = client
	l.UserAgent = perfbench.RecordUA
	p := engine.NewPage(engine.Config{Width: 1280, Height: 800, DPR: 1, Loader: l, ScriptingEnabled: true, UserAgent: perfbench.RecordUA,
		OnFrame: func(*image.RGBA, image.Rectangle) {}, OnConsole: func(string, string) {},
		OnDialog: func(kind, msg, def string) (string, bool) { return def, true }})
	defer p.Close()
	p.Navigate(u)
	wctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	p.WaitIdle(wctx)
	cancel()
	for i := 0; i < 30 && ctx.Err() == nil; i++ {
		p.SendInput(platform.WheelEvent{X: 640, Y: 400, DY: 300, DeltaMode: platform.DeltaPixel})
		sleep(ctx, 300*time.Millisecond)
	}
	sleep(ctx, 8*time.Second)
}

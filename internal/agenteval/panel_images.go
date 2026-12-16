package agenteval

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

// PanelCapture identifies a source screenshot in the saved results.
// Pi receives only a temporary copy with a neutral name.
type PanelCapture struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// An empty tmp records the evidence without staging a new model call.
func panelImages(dir, tmp string, c Case, a, b *Run, originalSide string) ([]string, []PanelCapture, error) {
	if a == nil || b == nil || a.Case != c.ID || b.Case != c.ID || a.Repetition != b.Repetition || a.Dir == b.Dir {
		return nil, nil, errors.New("visual comparison requires distinct matched runs")
	}
	if originalSide == "B" {
		a, b = b, a
	} else if originalSide != "A" {
		return nil, nil, errors.New("invalid original side in visual comparison")
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	// Don't compare a populated result on one side to an unfinished task on
	// the other. Workflow completion is measured independently.
	after := len(c.Workflow) > 0 && a.Journey != nil && a.Journey.Passed && b.Journey != nil && b.Journey.Passed
	var files []string
	var evidence []PanelCapture
	for i, r := range []*Run{a, b} {
		paths, err := panelPaths(r, len(c.Workflow), after)
		if err != nil {
			return nil, nil, err
		}
		for k, file := range paths {
			body, err := root.ReadFile(file)
			if err != nil {
				return nil, nil, err
			}
			if err := checkCapture(body, k); err != nil {
				return nil, nil, fmt.Errorf("invalid panel image %s: %w", file, err)
			}
			if tmp != "" {
				dest := filepath.Join(tmp, fmt.Sprintf("%c-%d.png", 'A'+i, k+1))
				if err := os.WriteFile(dest, body, 0600); err != nil {
					return nil, nil, err
				}
				files = append(files, dest)
			}
			evidence = append(evidence, PanelCapture{File: file, SHA256: fmt.Sprintf("%x", sha256.Sum256(body))})
		}
	}
	return files, evidence, nil
}

func panelPaths(r *Run, steps int, after bool) ([]string, error) {
	if !fs.ValidPath(r.Dir) || r.Dir == "." || r.Browser == nil || len(r.Browser.CaptureErrors) > 0 {
		return nil, errors.New("missing or incomplete browser evidence for visual comparison")
	}
	var files []string
	for _, name := range []string{"desktop-light", "phone-light"} {
		want := path.Join(r.Dir, name+".png")
		found := false
		for _, s := range r.Browser.Shots {
			if s.Name != name {
				continue
			}
			if found || s.File != want || s.Dark {
				return nil, fmt.Errorf("inconsistent %s evidence", name)
			}
			found = true
		}
		if !found {
			return nil, fmt.Errorf("missing %s evidence", name)
		}
		files = append(files, want)
	}
	if steps > 0 {
		j := r.Journey
		if j == nil || j.Error != "" || j.Total != steps {
			return nil, errors.New("missing workflow evidence for visual comparison")
		}
		if after {
			if j.Completed != steps || len(j.Attempts) == 0 {
				return nil, errors.New("incomplete workflow evidence for visual comparison")
			}
			last := j.Attempts[len(j.Attempts)-1]
			if !last.Settled {
				return nil, errors.New("missing settled final workflow evidence")
			}
			if !last.Completed || last.Step != steps || last.Shot != fmt.Sprintf("interaction-%03d.png", len(j.Attempts)) {
				return nil, errors.New("missing final workflow screenshot")
			}
			files = append(files, path.Join(r.Dir, last.Shot))
		}
	}
	return files, nil
}

// BrowserPass captures desktop at 1x and phone at 2x. The interaction
// session captures at 1x. Reject truncated images as well as swapped views.
func checkCapture(body []byte, index int) error {
	want := []image.Point{{X: 1280, Y: 800}, {X: 780, Y: 1688}, {X: 390, Y: 844}}[index]
	cfg, err := png.DecodeConfig(bytes.NewReader(body))
	if err != nil {
		return err
	}
	if image.Pt(cfg.Width, cfg.Height) != want {
		return fmt.Errorf("expected %d×%d, got %d×%d", want.X, want.Y, cfg.Width, cfg.Height)
	}
	_, err = png.Decode(bytes.NewReader(body))
	return err
}

// Render four high-contrast numerals without requiring fonts on the host.
// Keep the code out of the filenames, prompt and command line.
var cardDigits = [10][7]string{
	{"01110", "10001", "10001", "10001", "10001", "10001", "01110"},
	{"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	{"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	{"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	{"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	{"11111", "10000", "10000", "11110", "00001", "00001", "11110"},
	{"01110", "10000", "10000", "11110", "10001", "10001", "01110"},
	{"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	{"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	{"01110", "10001", "10001", "01111", "00001", "00001", "01110"},
}

const cardScale = 12

func writeCard(file, code string) error {
	const scale = cardScale
	img := image.NewGray(image.Rect(0, 0, 30*scale, 11*scale))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	for i, d := range code {
		for y, row := range cardDigits[d-'0'] {
			for x, p := range row {
				if p == '1' {
					at := image.Pt((2+7*i+x)*scale, (2+y)*scale)
					draw.Draw(img, image.Rect(0, 0, scale, scale).Add(at), image.Black, image.Point{}, draw.Src)
				}
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return err
	}
	return os.WriteFile(file, buf.Bytes(), 0600)
}

package kbimport

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// TikZ figures are compiled standalone in the TeX Live image: XeLaTeX with the
// dvisvgm PGF driver, then dvisvgm --no-fonts so every glyph is a path and the
// browser needs no font. A second pass with the default driver gives PNGs for the
// figures that must fall back to attachments. Nothing from the book repository is
// mounted: the sources are copied into a scratch directory first.

// DefaultTeXImage is the TeX Live image of the lecture-notes template.
const DefaultTeXImage = "latex-lecture-notes:tl2025"

// fontColorRe finds \color inside a TikZ font key: the dvisvgm driver leaves its
// group open there, so it becomes the equivalent text colour.
var fontColorRe = regexp.MustCompile(`(font=[^,\]\n]*?)\\color\{([^}]*)\}`)

// FigureJob is one figure to compile.
type FigureJob struct {
	Name   string // unique, [a-z0-9-]
	Source string // the figure's TeX (usually a tikzpicture)
	Macros string // \newcommand lines of the chapter
	Lang   string // ja | en
}

// FigureOut is a compiled figure.
type FigureOut struct {
	SVG []byte
	PNG []byte
	Log string
	Err string
}

// Compiler runs the TeX toolchain in Docker.
type Compiler struct {
	Image   string
	Scratch string // parent of the build directory (default os.TempDir)
	Jobs    int    // parallel builds in the container
	Timeout time.Duration
}

// figurePreamble is the standalone document of one figure. Japanese fonts are scaled
// as the books' luatexja-preset match option sets them (1zw = 0.962 of the font size).
func figurePreamble(svg bool, lang, macros string) string {
	var b strings.Builder
	if svg {
		b.WriteString(`\def\pgfsysdriver{pgfsys-dvisvgm.def}\PassOptionsToPackage{dvisvgm}{xcolor}` + "\n")
	}
	b.WriteString(`\documentclass[border=2pt]{standalone}
\usepackage{tikz}
\usepackage{amsmath,amssymb}
\usepackage{fontspec}
\setmainfont{LibertinusSerif-Regular.otf}[BoldFont=LibertinusSerif-Bold.otf,ItalicFont=LibertinusSerif-Italic.otf]
\setsansfont{LibertinusSans-Regular.otf}[BoldFont=LibertinusSans-Bold.otf,ItalicFont=LibertinusSans-Italic.otf]
\usepackage{xeCJK}
\setCJKmainfont{HaranoAjiMincho-Regular.otf}[BoldFont=HaranoAjiGothic-Bold.otf,Scale=0.962216]
\setCJKsansfont{HaranoAjiGothic-Regular.otf}[BoldFont=HaranoAjiGothic-Bold.otf,Scale=0.962216]
\setCJKmonofont{HaranoAjiGothic-Regular.otf}[Scale=0.962216]
\usepackage{xcolor}
\definecolor{ln-accent}{HTML}{1F4E79}
\definecolor{ln-rule}{HTML}{B0B0B0}
\definecolor{ln-muted}{HTML}{555555}
\definecolor{ln-tip}{HTML}{2E7D32}
\definecolor{ln-caution}{HTML}{C62828}
\definecolor{ln-source}{HTML}{6A1B9A}
\definecolor{ln-box}{HTML}{F4F6F8}
\usepackage{siunitx}
\sisetup{per-mode=symbol}
\DeclareSIUnit{\flop}{FLOP}
\usetikzlibrary{arrows.meta,positioning,shapes,calc,fit,backgrounds,patterns,decorations.pathreplacing,matrix,shapes.multipart}
`)
	if lang == "en" {
		b.WriteString(`\makeatletter\newcommand*{\iflangja}{\@secondoftwo}\makeatother` + "\n" + `\newcommand{\ja}[1]{}\newcommand{\en}[1]{#1}` + "\n")
	} else {
		b.WriteString(`\makeatletter\newcommand*{\iflangja}{\@firstoftwo}\makeatother` + "\n" + `\newcommand{\ja}[1]{#1}\newcommand{\en}[1]{}` + "\n")
	}
	b.WriteString(`\providecommand{\term}[2][]{\textbf{#2}}` + "\n")
	b.WriteString(macros + "\n")
	b.WriteString(`\begin{document}` + "\n" + `\input{fig}` + "\n" + `\end{document}` + "\n")
	return b.String()
}

// Available reports whether docker and the image are usable.
func (c Compiler) Available(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", c.Image).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker image %s: %v: %s", c.Image, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Compile builds every job; svg selects the SVG pass, else the PNG pass.
func (c Compiler) Compile(ctx context.Context, jobs []FigureJob, svg bool) (map[string]*FigureOut, error) {
	out := map[string]*FigureOut{}
	if len(jobs) == 0 {
		return out, nil
	}
	dir, err := os.MkdirTemp(c.Scratch, "kbimport-fig-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o777); err != nil {
		return nil, err
	}
	for _, j := range jobs {
		jd := filepath.Join(dir, j.Name)
		if err := os.MkdirAll(jd, 0o777); err != nil {
			return nil, err
		}
		_ = os.Chmod(jd, 0o777)
		if err := os.WriteFile(filepath.Join(jd, "fig.tex"), []byte(fontColorRe.ReplaceAllString(j.Source, "$1, text=$2")), 0o644); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(jd, "main.tex"), []byte(figurePreamble(svg, j.Lang, j.Macros)), 0o644); err != nil {
			return nil, err
		}
	}
	step := `timeout 180 xelatex -no-pdf -interaction=nonstopmode -halt-on-error main.tex >build.log 2>&1 && dvisvgm --no-fonts -o fig.svg main.xdv >>build.log 2>&1`
	if !svg {
		step = `timeout 180 xelatex -interaction=nonstopmode -halt-on-error main.tex >build.log 2>&1 && gs -q -dSAFER -dBATCH -dNOPAUSE -sDEVICE=png16m -r160 -dTextAlphaBits=4 -dGraphicsAlphaBits=4 -sOutputFile=fig.png main.pdf >>build.log 2>&1`
	}
	// the first build alone creates the format and font caches the others share
	one := "sh -c 'cd \"{}\" && " + step + " || true'"
	script := "cd /work && ls -d */ | sed 's#/$##' > jobs.txt && head -n 1 jobs.txt | xargs -I{} " + one +
		" && tail -n +2 jobs.txt | xargs -P " + fmt.Sprint(max(1, c.Jobs)) + " -I{} " + one + "\n"
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(script), 0o755); err != nil {
		return nil, err
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = 60 * time.Minute
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	name := "kbimport-tex-" + filepath.Base(dir)
	cmd := exec.CommandContext(cctx, "docker", "run", "--rm", "--name", name, "--network", "none", "--memory", "8g",
		"-v", dir+":/work", "-w", "/work", c.Image, "sh", "/work/run.sh")
	cmd.Cancel = func() error {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		return cmd.Process.Kill()
	}
	if b, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("docker run: %v: %s", err, tail(string(b), 400))
	}
	for _, j := range jobs {
		jd := filepath.Join(dir, j.Name)
		fo := &FigureOut{}
		logb, _ := os.ReadFile(filepath.Join(jd, "build.log"))
		fo.Log = string(logb)
		target := "fig.svg"
		if !svg {
			target = "fig.png"
		}
		data, err := os.ReadFile(filepath.Join(jd, target))
		if err != nil || len(data) == 0 {
			fo.Err = "build failed: " + texError(fo.Log, filepath.Join(jd, "main.log"))
		} else if svg {
			fo.SVG = data
		} else {
			fo.PNG = data
		}
		out[j.Name] = fo
	}
	return out, nil
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// texError picks the first TeX error line from the log.
func texError(build, logPath string) string {
	data, _ := os.ReadFile(logPath)
	for _, ln := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(ln, "!") {
			return strings.TrimSpace(ln)
		}
	}
	return strings.TrimSpace(tail(build, 200))
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

type Kata struct {
	Name        string   `json:"name"`
	SshUrl      string   `json:"ssh_url"`
	HtmlUrl     string   `json:"html_url"`
	CloneUrl    string   `json:"clone_url"`
	Stars       int      `json:"stargazers_count"`
	Topics      []string `json:"topics"`
	Description string   `json:"description"`
	goLines     int
	done        []time.Time
}

type Katas []Kata

func getKatas(url string) (Katas, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s: %s", url, resp.Status, b)
	}

	var katas Katas
	if err := json.Unmarshal(b, &katas); err != nil {
		return nil, err
	}
	return katas, nil
}

type customSort struct {
	katas Katas
	less  func(x, y Kata) bool
}

func (x customSort) Len() int           { return len(x.katas) }
func (x customSort) Less(i, j int) bool { return x.less(x.katas[i], x.katas[j]) }
func (x customSort) Swap(i, j int)      { x.katas[i], x.katas[j] = x.katas[j], x.katas[i] }

// sortKatas sorts katas by column. Not all columns are sortable. Secondary sort
// orders is always by kata name.
func sortKatas(katas Katas, column *string) {
	sort.Sort(customSort{katas, func(x, y Kata) bool {
		switch strings.ToLower(*column) {
		case "name":
			if x.Name != y.Name {
				return x.Name < y.Name
			}
		case "desc", "description":
			if x.Description != y.Description {
				return x.Description < y.Description
			}
		case "lines":
			if x.goLines != y.goLines {
				return x.goLines < y.goLines
			}
		case "done":
			if len(x.done) != len(y.done) {
				return len(x.done) < len(y.done)
			}
		case "last", "last done":
			if lastTime(x.done) != lastTime(y.done) {
				return lastTime(x.done).After(lastTime(y.done))
			}
		default:
			log.Fatalf("we don't sort by %s here", *column)
		}
		if x.Name != y.Name {
			return x.Name < y.Name
		}
		return false
	}})
}

func (katas Katas) getStats(file string) error {
	data, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	done := make(map[string][]time.Time)
	if err := json.Unmarshal(data, &done); err != nil {
		return fmt.Errorf("parsing %s: %v", file, err)
	}
	for i := range katas {
		katas[i].done = done[katas[i].Name]
	}
	return nil
}

func (katas Katas) storeStats(donefile, kata string) error {
	for i := range katas {
		if katas[i].Name == kata {
			katas[i].done = append(katas[i].done, time.Now())
		}
	}

	stats := make(map[string][]time.Time)
	for _, kata := range katas {
		stats[kata.Name] = kata.done
	}
	data, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		return err
	}

	// Create the file (and its directory) if it doesn't exist yet.
	if err := os.MkdirAll(filepath.Dir(donefile), 0755); err != nil {
		return err
	}
	return os.WriteFile(donefile, data, 0644)
}

func cloneAndCount(k Kata) (lines int, err error) {
	dir, err := os.MkdirTemp("", "kata")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)

	// Retry because GitHub sometimes answers parallel clones with HTTP 503.
	const attempts = 3
	for i := 1; i <= attempts; i++ {
		var out []byte
		out, err = exec.Command("git", "clone", "--quiet", "--depth", "1", k.CloneUrl, dir).CombinedOutput()
		if err == nil {
			break
		}
		err = fmt.Errorf("git clone %s: %v: %s", k.CloneUrl, err, strings.TrimSpace(string(out)))
		if i < attempts {
			os.RemoveAll(dir) // clean up a partial clone before retrying
			time.Sleep(time.Duration(i) * time.Second)
		}
	}
	if err != nil {
		return
	}

	return countGo(dir)
}

func filter(katas Katas, fn func(Kata) bool) []Kata {
	var filtered []Kata
	for _, k := range katas {
		if fn(k) {
			filtered = append(filtered, k)
		}
	}
	return filtered
}

func show(k Kata) bool {
	var hidden = []string{".github", "gokatas"}
	for _, name := range hidden {
		if k.Name == name {
			return false
		}
	}
	return true
}

func printKatas(katas Katas, wide *bool) {
	tw := new(tabwriter.Writer).Init(os.Stdout, 0, 8, 2, ' ', 0)
	if *wide {
		const format = "%v\t%v\t%v\t%v\t%v\t%v\t%v\n"
		fmt.Fprintf(tw, format, "Name", "Description", "Lines", "Done", "Last done", "Topics", "URL")
		fmt.Fprintf(tw, format, "----", "-----------", "-----", "----", "---------", "------", "---")
		for _, k := range katas {
			fmt.Fprintf(tw, format,
				k.Name,
				k.Description,
				k.goLines,
				fmt.Sprintf("%dx", len(k.done)),
				humanize(lastTime(k.done)),
				strings.Join(k.Topics, " "),
				k.CloneUrl,
			)
		}

	} else {
		const format = "%v\t%v\t%v\t%v\t%v\n"
		fmt.Fprintf(tw, format, "Name", "Description", "Lines", "Done", "Last done")
		fmt.Fprintf(tw, format, "----", "-----------", "-----", "----", "---------")
		for _, k := range katas {
			fmt.Fprintf(tw, format,
				k.Name,
				k.Description,
				k.goLines,
				fmt.Sprintf("%dx", len(k.done)),
				humanize(lastTime(k.done)),
			)
		}
	}
	tw.Flush()
}

func countGo(dir string) (lines int, err error) {
	visit := func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && filepath.Ext(path) == ".go" {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			n := len(strings.Split(string(b), "\n"))
			lines += n
		}
		return nil
	}
	err = filepath.WalkDir(dir, visit)
	return
}

func lastTime(times []time.Time) time.Time {
	var last time.Time
	for _, t := range times {
		if t.After(last) {
			last = t
		}
	}
	return last
}

// humanize makes the time easier to read for humans.
func humanize(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := daysAgo(t)
	w := "day"
	if d != 1 {
		w += "s"
	}
	return fmt.Sprintf("%d %s ago", d, w)
}

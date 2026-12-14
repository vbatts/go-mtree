package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sirupsen/logrus"
	cli "github.com/urfave/cli/v2"
	"github.com/vbatts/go-mtree"
	"github.com/vbatts/go-mtree/oci"
)

// configEnv is for using another configuration file than the default one.
const configEnv = "GOMTREE_OCI_CONFIG"

// config has the defaults for creating specs. It is a JSON file.
type config struct {
	keywordChanges
}

// keywordChanges are changes to a list of keywords, which are applied in the
// order of the fields. These are the same as the options with these names.
type keywordChanges struct {
	Use    []string `json:"use-keywords,omitempty"`
	Add    []string `json:"add-keywords,omitempty"`
	Remove []string `json:"remove-keywords,omitempty"`
}

// apply returns the resulting keywords, without duplicates. The base is not
// changed.
func (k keywordChanges) apply(base []mtree.Keyword) ([]mtree.Keyword, error) {
	use, err := parseKeywords(k.Use)
	if err != nil {
		return nil, err
	}
	if len(use) > 0 {
		base = use
	}
	add, err := parseKeywords(k.Add)
	if err != nil {
		return nil, err
	}
	keywords, err := k.remove(slices.Concat(base, add))
	if err != nil {
		return nil, err
	}
	// For the library, an empty list is for its defaults.
	if keywords == nil || len(keywords) == 0 {
		return nil, errors.New("there are no keywords left")
	}
	return keywords, nil
}

// named returns the keywords that are asked for by name, so which a spec has to
// have. It is empty if there are none.
func (k keywordChanges) named() ([]mtree.Keyword, error) {
	keywords, err := parseKeywords(slices.Concat(k.Use, k.Add))
	if err != nil {
		return nil, err
	}
	return k.remove(keywords)
}

// remove returns the keywords without those to remove, and without duplicates.
func (k keywordChanges) remove(keywords []mtree.Keyword) ([]mtree.Keyword, error) {
	if slices.Contains(k.Remove, "all") {
		return nil, nil
	}
	remove, err := parseKeywords(k.Remove)
	if err != nil {
		return nil, err
	}
	var kept []mtree.Keyword
	for _, kw := range keywords {
		if !slices.Contains(remove, kw) && !slices.Contains(kept, kw) {
			kept = append(kept, kw)
		}
	}
	return kept, nil
}

// parseKeywords returns the keywords without synonyms. One that does not exist is
// an error, as it would otherwise have no effect without notice.
func parseKeywords(names []string) ([]mtree.Keyword, error) {
	var keywords []mtree.Keyword
	for _, name := range names {
		kw := mtree.KeywordSynonym(name)
		if _, ok := mtree.KeywordFuncs[kw]; !ok {
			return nil, fmt.Errorf("unknown keyword %q", name)
		}
		keywords = append(keywords, kw)
	}
	return keywords, nil
}

func useKeywordsFlag(usage string) cli.Flag {
	return &cli.StringFlag{Name: "use-keywords", Aliases: []string{"k"}, Usage: usage}
}

func addKeywordsFlag(usage string) cli.Flag {
	return &cli.StringFlag{Name: "add-keywords", Aliases: []string{"K"}, Usage: usage}
}

func removeKeywordsFlag(usage string) cli.Flag {
	return &cli.StringFlag{Name: "remove-keywords", Aliases: []string{"R"}, Usage: usage}
}

// keywordFlagValues returns the changes from the flags. Those that a command does
// not have are empty.
func keywordFlagValues(c *cli.Context) (keywordChanges, error) {
	var k keywordChanges
	for _, flag := range []struct {
		name string
		to   *[]string
	}{
		{"use-keywords", &k.Use},
		{"add-keywords", &k.Add},
		{"remove-keywords", &k.Remove},
	} {
		*flag.to = strings.Fields(strings.ReplaceAll(c.String(flag.name), ",", " "))
		if c.IsSet(flag.name) && (*flag.to == nil || len(*flag.to) == 0) {
			return k, fmt.Errorf("--%s needs at least one keyword", flag.name)
		}
	}
	return k, nil
}

// defaultKeywords returns those to create specs with, unless there are flags to
// change these.
func defaultKeywords(c *cli.Context) ([]mtree.Keyword, error) {
	path, conf, err := loadConfig(c.String("config"))
	if err != nil {
		return nil, err
	}
	keywords, err := conf.apply(oci.DefaultKeywords)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return keywords, nil
}

// loadConfig reads the configuration file. With an empty path it is the default
// one, which does not have to exist.
func loadConfig(path string) (string, config, error) {
	var conf config
	optional := path == ""
	if optional {
		dir, err := os.UserConfigDir()
		if err != nil {
			logrus.Debugf("no configuration file: %v", err)
			return "", conf, nil
		}
		path = filepath.Join(dir, "gomtree", "oci.json")
	}
	f, err := os.Open(path)
	if optional && errors.Is(err, fs.ErrNotExist) {
		return path, conf, nil
	} else if err != nil {
		return path, conf, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&conf); err != nil {
		return path, conf, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return path, conf, fmt.Errorf("%s: there is more after the JSON object", path)
	}
	logrus.Debugf("using the configuration file %s", path)
	return path, conf, nil
}

// Copyright 2014 Google Inc. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package pathtools

import (
	"errors"
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

//go:generate go run ../gobtools/codegen

var GlobMultipleRecursiveErr = errors.New("pattern contains multiple '**'")
var GlobLastRecursiveErr = errors.New("pattern has '**' as last path element")
var GlobInvalidRecursiveErr = errors.New("pattern contains other characters between '**' and path separator")
var GlobInvalidBracesErr = errors.New("brace expansion elements cannot cross path components")
var GlobBraceMetaErr = errors.New("brace expansion elements cannot contain meta-characters")
var GlobBraceDuplicateErr = errors.New("brace expansion cannot contain duplicate elements")

// @auto-generate: gob
type GlobArgs struct {
	Pattern                string
	Excludes               []string
	Follow                 ShouldFollowSymlinks
	FilterDanglingSymlinks bool
	ExpandBraces           bool
}

func (g *GlobArgs) Equal(other GlobArgs) bool {
	return g.Pattern == other.Pattern &&
		g.Follow == other.Follow &&
		g.FilterDanglingSymlinks == other.FilterDanglingSymlinks &&
		g.ExpandBraces == other.ExpandBraces &&
		slices.Equal(g.Excludes, other.Excludes)
}

// GlobResult is a container holding the results of a call to Glob.
// LINT.IfChange
type GlobResult struct {
	// Args are all the inputs used to create the glob
	Args GlobArgs

	// Matches is the list of files or directories that matched the pattern but not the excludes.
	Matches []string

	// Deps is the list of files or directories that must be depended on to regenerate the glob.
	Deps []string

	// MeowSourceOnly marks globs whose membership is refreshed by Runa when
	// running through Meow. Soong still checks these globs for ordinary builds.
	MeowSourceOnly bool
}

// LINT.ThenChange(glob_cache.go)

// FileList returns the list of files matched by a glob for writing to an output file.
func (result GlobResult) FileList() []byte {
	return []byte(strings.Join(result.Matches, "\n") + "\n")
}

// glob returns the list of files and directories that match the given pattern
// but do not match the given exclude patterns, along with the list of
// directories and other dependencies that were searched to construct the file
// list.  The supported glob and exclude patterns are equivalent to
// filepath.Glob, with an extension that recursive glob (** matching zero or
// more complete path entries) is supported. Any directories in the matches
// list will have a '/' suffix.
//
// In general ModuleContext.GlobWithDeps or SingletonContext.GlobWithDeps
// should be used instead, as they will automatically set up dependencies
// to rerun the primary builder when the list of matching files changes.
func glob(fs FileSystem, args GlobArgs) (GlobResult, error) {
	pattern := args.Pattern
	excludes := args.Excludes
	follow := args.Follow

	if filepath.Base(pattern) == "**" {
		return GlobResult{}, GlobLastRecursiveErr
	}

	if args.ExpandBraces {
		if err := validateBraces(pattern); err != nil {
			return GlobResult{}, err
		}
		for _, exclude := range excludes {
			if err := validateBraces(exclude); err != nil {
				return GlobResult{}, err
			}
		}
	}

	matches, deps, err := recurseGlob(fs, pattern, false, follow, args.ExpandBraces)

	if err != nil {
		return GlobResult{}, err
	}

	if args.ExpandBraces && len(excludes) > 0 {
		var expandedExcludes []string
		for _, e := range excludes {
			exp, err := expandBraces(e)
			if err != nil {
				return GlobResult{}, err
			}
			expandedExcludes = append(expandedExcludes, exp...)
		}
		excludes = expandedExcludes
	}

	matches, err = filterExcludes(matches, excludes)
	if err != nil {
		return GlobResult{}, err
	}

	// If the pattern has wildcards, we added dependencies on the
	// containing directories to know about changes.
	//
	// If the pattern didn't have wildcards, and didn't find matches, the
	// most specific found directories were added.
	//
	// But if it didn't have wildcards, and did find a match, no
	// dependencies were added, so add the match itself to detect when it
	// is removed.
	if !isWild(pattern, args.ExpandBraces) {
		deps = append(deps, matches...)
	}

	filteredMatches := make([]string, 0, len(matches))
	for _, match := range matches {
		var info os.FileInfo
		if follow == DontFollowSymlinks {
			info, err = fs.Lstat(match)
			if err == nil && args.FilterDanglingSymlinks {
				_, err = fs.Stat(match)
				if os.IsNotExist(err) {
					// Is a dangling symlink, filter it out
					continue
				}
			}
		} else {
			info, err = fs.Stat(match)
			if os.IsNotExist(err) {
				// ErrNotExist from Stat may be due to a dangling symlink, retry with lstat.
				info, err = fs.Lstat(match)
				if err == nil && args.FilterDanglingSymlinks {
					// Is a dangling symlink, filter it out
					continue
				}
			}
		}
		if err != nil {
			return GlobResult{}, err
		}

		if info.IsDir() {
			match = match + "/"
		}
		filteredMatches = append(filteredMatches, match)
	}
	if len(filteredMatches) == 0 {
		matches = nil
	} else {
		matches = filteredMatches
	}

	return GlobResult{
		Args:    args,
		Matches: matches,
		Deps:    deps,
	}, nil
}

// recurseGlob is a recursive helper function to handle globbing each level of the pattern individually,
// allowing searched directories to be tracked.  Also handles the recursive glob pattern, **.
func recurseGlob(fs FileSystem, pattern string, hasRecursive bool,
	follow ShouldFollowSymlinks, expandBracesFlag bool) (matches, dirs []string, err error) {

	if !isWild(pattern, expandBracesFlag) {
		// If there are no wilds in the pattern, check whether the file exists or not.
		// Uses filepath.Glob instead of manually statting to get consistent results.
		pattern = filepath.Clean(pattern)
		matches, err = fs.glob(pattern)
		if err != nil {
			return matches, dirs, err
		}

		if len(matches) == 0 {
			// Some part of the non-wild pattern didn't exist.  Add the last existing directory
			// as a dependency.
			var matchDirs []string
			for len(matchDirs) == 0 {
				pattern = filepath.Dir(pattern)
				matchDirs, err = fs.glob(pattern)
				if err != nil {
					return matches, dirs, err
				}
			}
			dirs = append(dirs, matchDirs...)
		}
		return matches, dirs, err
	}

	dir, file := quickSplit(pattern)

	if file == "**" {
		if hasRecursive {
			return matches, dirs, GlobMultipleRecursiveErr
		}
		hasRecursive = true
	} else if strings.Contains(file, "**") {
		return matches, dirs, GlobInvalidRecursiveErr
	}

	dirMatches, dirs, err := recurseGlob(fs, dir, hasRecursive, follow, expandBracesFlag)
	if err != nil {
		return nil, nil, err
	}

	for _, m := range dirMatches {
		isDir, err := fs.IsDir(m)
		if os.IsNotExist(err) {
			if isSymlink, _ := fs.IsSymlink(m); isSymlink {
				return nil, nil, fmt.Errorf("dangling symlink: %s", m)
			}
		}
		if err != nil {
			return nil, nil, fmt.Errorf("unexpected error after glob: %s", err)
		}

		if isDir {
			if file == "**" {
				recurseDirs, err := fs.ListDirsRecursive(m, follow)
				if err != nil {
					return nil, nil, err
				}
				matches = append(matches, recurseDirs...)
			} else {
				dirs = append(dirs, m)
				var expandedFiles []string
				if expandBracesFlag {
					expandedFiles, err = expandBraces(file)
					if err != nil {
						return nil, nil, err
					}
				} else {
					expandedFiles = []string{file}
				}
				for _, f := range expandedFiles {
					newMatches, err := fs.glob(filepath.Join(MatchEscape(m), f))
					if err != nil {
						return nil, nil, err
					}
					if len(f) > 0 && f[0] != '.' {
						newMatches = filterDotFiles(newMatches)
					}
					matches = append(matches, newMatches...)
				}
			}
		}
	}

	return matches, dirs, nil
}

// Faster version of dir, file := filepath.Dir(path), filepath.File(path) with no allocations
// Similar to filepath.Split, but returns "." if dir is empty and trims trailing slash if dir is
// not "/".  Returns ".", "" if path is "."
func quickSplit(path string) (dir, file string) {
	if path == "." {
		return ".", ""
	}
	dir, file = filepath.Split(path)
	switch dir {
	case "":
		dir = "."
	case "/":
		// Nothing
	default:
		dir = dir[:len(dir)-1]
	}
	return dir, file
}

func isWild(pattern string, expandBraces bool) bool {
	if strings.ContainsAny(pattern, "*?[") {
		return true
	}
	if expandBraces && hasBraceExpansion(pattern) {
		return true
	}
	return false
}

func validateBraces(s string) error {
	i := 0
	for i < len(s) {
		if s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == '{' {
			openIdx := i
			depth := 1
			j := i + 1
			hasSlash := false
			hasMeta := false
			var commaList []int
			for j < len(s) && depth > 0 {
				if s[j] == '\\' {
					j += 2
					continue
				}
				if s[j] == '/' {
					hasSlash = true
				}
				if s[j] == '*' || s[j] == '?' || s[j] == '[' || s[j] == ']' {
					hasMeta = true
				}
				if s[j] == '{' {
					hasMeta = true
					depth++
				} else if s[j] == '}' {
					depth--
					if depth == 0 {
						break
					}
				} else if s[j] == ',' && depth == 1 {
					commaList = append(commaList, j)
				}
				j++
			}
			if depth == 0 {
				if hasSlash {
					return GlobInvalidBracesErr
				}
				if len(commaList) > 0 {
					if hasMeta {
						return GlobBraceMetaErr
					}
					// Check for duplicate elements in this brace group
					elements := make(map[string]bool, len(commaList)+1)
					prev := openIdx + 1
					for _, c := range commaList {
						elem := s[prev:c]
						if elements[elem] {
							return GlobBraceDuplicateErr
						}
						elements[elem] = true
						prev = c + 1
					}
					elem := s[prev:j]
					if elements[elem] {
						return GlobBraceDuplicateErr
					}
				}
				i = j + 1
				continue
			}
			i = openIdx + 1
			continue
		}
		i++
	}
	return nil
}

func findFirstBrace(s string) (start, end int, commas []int, err error) {
	i := 0
	for i < len(s) {
		if s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == '{' {
			openIdx := i
			depth := 1
			var commaList []int
			j := i + 1
			hasSlash := false
			hasMeta := false
			for j < len(s) && depth > 0 {
				if s[j] == '\\' {
					j += 2
					continue
				}
				if s[j] == '/' {
					hasSlash = true
				}
				if s[j] == '*' || s[j] == '?' || s[j] == '[' || s[j] == ']' {
					hasMeta = true
				}
				if s[j] == '{' {
					hasMeta = true
					depth++
				} else if s[j] == '}' {
					depth--
					if depth == 0 {
						break
					}
				} else if s[j] == ',' && depth == 1 {
					commaList = append(commaList, j)
				}
				j++
			}

			if depth == 0 {
				if hasSlash {
					return -1, -1, nil, GlobInvalidBracesErr
				}
				if len(commaList) > 0 {
					if hasMeta {
						return -1, -1, nil, GlobBraceMetaErr
					}
					return openIdx, j, commaList, nil
				}
				i = j + 1
				continue
			}
			i = openIdx + 1
			continue
		}
		i++
	}
	return -1, -1, nil, nil
}

func expandBraces(s string) ([]string, error) {
	if err := validateBraces(s); err != nil {
		return nil, err
	}
	results, err := expandBracesHelper(s)
	if err != nil {
		return nil, err
	}
	if len(results) > 1 {
		seen := make(map[string]bool, len(results))
		for _, r := range results {
			if seen[r] {
				return nil, GlobBraceDuplicateErr
			}
			seen[r] = true
		}
	}
	return results, nil
}

func expandBracesHelper(s string) ([]string, error) {
	start, end, commas, err := findFirstBrace(s)
	if err != nil {
		return nil, err
	}
	if start == -1 {
		return []string{s}, nil
	}

	prefix := s[:start]
	suffix := s[end+1:]

	var elements []string
	prev := start + 1
	for _, c := range commas {
		elements = append(elements, s[prev:c])
		prev = c + 1
	}
	elements = append(elements, s[prev:end])

	var results []string
	for _, elem := range elements {
		expanded, err := expandBracesHelper(prefix + elem + suffix)
		if err != nil {
			return nil, err
		}
		results = append(results, expanded...)
	}

	return results, nil
}

func hasBraceExpansion(s string) bool {
	start, _, _, err := findFirstBrace(s)
	return err != nil || start != -1
}

// Filters the strings in matches based on the glob patterns in excludes.  Hierarchical (a/*) and
// recursive (**) glob patterns are supported.
func filterExcludes(matches []string, excludes []string) ([]string, error) {
	if len(excludes) == 0 {
		return matches, nil
	}

	var ret []string
matchLoop:
	for _, m := range matches {
		for _, e := range excludes {
			exclude, err := Match(e, m)
			if err != nil {
				return nil, err
			}
			if exclude {
				continue matchLoop
			}
		}
		ret = append(ret, m)
	}

	return ret, nil
}

// filterDotFiles filters out files that start with '.'
func filterDotFiles(matches []string) []string {
	ret := make([]string, 0, len(matches))

	for _, match := range matches {
		_, name := filepath.Split(match)
		if name[0] == '.' {
			continue
		}
		ret = append(ret, match)
	}

	return ret
}

// Match returns true if name matches pattern using the same rules as filepath.Match, but supporting
// recursive globs (**).
func Match(pattern, name string) (bool, error) {
	if filepath.Base(pattern) == "**" {
		return false, GlobLastRecursiveErr
	}

	patternDir := pattern[len(pattern)-1] == '/'
	nameDir := name[len(name)-1] == '/'

	if patternDir != nameDir {
		return false, nil
	}

	if nameDir {
		name = name[:len(name)-1]
		pattern = pattern[:len(pattern)-1]
	}

	for {
		var patternFile, nameFile string
		pattern, patternFile = filepath.Dir(pattern), filepath.Base(pattern)

		if patternFile == "**" {
			if strings.Contains(pattern, "**") {
				return false, GlobMultipleRecursiveErr
			}
			// Test if the any prefix of name matches the part of the pattern before **
			for {
				if name == "." || name == "/" {
					return name == pattern, nil
				}
				if match, err := filepath.Match(pattern, name); err != nil {
					return false, err
				} else if match {
					return true, nil
				}
				name = filepath.Dir(name)
			}
		} else if strings.Contains(patternFile, "**") {
			return false, GlobInvalidRecursiveErr
		}

		name, nameFile = filepath.Dir(name), filepath.Base(name)

		if nameFile == "." && patternFile == "." {
			return true, nil
		} else if nameFile == "/" && patternFile == "/" {
			return true, nil
		} else if nameFile == "." || patternFile == "." || nameFile == "/" || patternFile == "/" {
			return false, nil
		}

		match, err := filepath.Match(patternFile, nameFile)
		if err != nil || !match {
			return match, err
		}
	}
}

// IsGlob returns true if the pattern contains any glob characters (*, ?, or [).
func IsGlob(pattern string) bool {
	return strings.IndexAny(pattern, "*?[") >= 0
}

// HasGlob returns true if any string in the list contains any glob characters (*, ?, or [).
func HasGlob(in []string) bool {
	for _, s := range in {
		if IsGlob(s) {
			return true
		}
	}

	return false
}

// WriteFileIfChanged wraps ioutil.WriteFile, but only writes the file if
// the files does not already exist with identical contents.  This can be used
// along with ninja restat rules to skip rebuilding downstream rules if no
// changes were made by a rule.
func WriteFileIfChanged(filename string, data []byte, perm os.FileMode) error {
	var isChanged bool

	dir := filepath.Dir(filename)
	err := os.MkdirAll(dir, 0777)
	if err != nil {
		return err
	}

	info, err := os.Stat(filename)
	if err != nil {
		if os.IsNotExist(err) {
			// The file does not exist yet.
			isChanged = true
		} else {
			return err
		}
	} else {
		if info.Size() != int64(len(data)) {
			isChanged = true
		} else {
			oldData, err := ioutil.ReadFile(filename)
			if err != nil {
				return err
			}

			if len(oldData) != len(data) {
				isChanged = true
			} else {
				for i := range data {
					if oldData[i] != data[i] {
						isChanged = true
						break
					}
				}
			}
		}
	}

	if isChanged {
		err = ioutil.WriteFile(filename, data, perm)
		if err != nil {
			return err
		}
	}

	return nil
}

var matchEscaper = strings.NewReplacer(
	`*`, `\*`,
	`?`, `\?`,
	`[`, `\[`,
	`]`, `\]`,
)

// MatchEscape returns its inputs with characters that would be interpreted by
func MatchEscape(s string) string {
	return matchEscaper.Replace(s)
}

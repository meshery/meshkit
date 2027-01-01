package walker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sirupsen/logrus"
)

// GithubContentAPI represents Github API v3 response
// to /repos/{owner}/{repo}/contents/{path}?ref={branch}
type GithubContentAPI struct {
	Name        string `json:"name,omitempty"`
	Path        string `json:"path,omitempty"`
	SHA         string `json:"sha,omitempty"`
	Size        int64  `json:"size,omitempty"`
	URL         string `json:"url,omitempty"`
	HTMLURL     string `json:"html_url,omitempty"`
	GitURL      string `json:"git_url,omitempty"`
	DownloadURL string `json:"download_url,omitempty"`
	Type        string `json:"type,omitempty"`
	// Content will be empty when the path is of a directory
	Content string `json:"content,omitempty"`
	// Encoding will be empty when the path is of a directory
	Encoding string `json:"encoding,omitempty"`
}

// GithubDirectoryContentAPI represents Github API v3 response
// to /repos/{owner}/{repo}/contents/{path}?ref={branch} when "path"
// is of a directory
type GithubDirectoryContentAPI []GithubContentAPI

// GithubFileInterceptor represents function signature which
// will be used on "file" nodes when the github walker traverses
// the paths
type GithubFileInterceptor func(GithubContentAPI) error

// GithubDirInterceptor represents function signature which
// will be used on "dir" nodes when the github walker traverses
// the paths
type GithubDirInterceptor func(GithubDirectoryContentAPI) error

// Github represents the Github Walker
type Github struct {
	owner           string
	repo            string
	branch          string
	root            string
	recurse         bool
	fileInterceptor GithubFileInterceptor
	dirInterceptor  GithubDirInterceptor
	token           string
	progressHook    ProgressHook
	apiBaseURL      string
}

// NewGithub returns a pointer to an instance of Github
func NewGithub() *Github {
	return &Github{
		branch:     "main",
		apiBaseURL: defaultGithubAPIBaseURL,
	}
}

// Owner sets github repository owner and returns a pointer
// to the same Github instance
func (g *Github) Owner(owner string) *Github {
	g.owner = owner
	return g
}

// Repo sets github repository and returns a pointer
// to the same Github instance
func (g *Github) Repo(repo string) *Github {
	g.repo = repo
	return g
}

// Branch sets github repository branch which
// will be traversed and returns a pointer
// to the same Github instance
func (g *Github) Branch(branch string) *Github {
	g.branch = branch
	return g
}

// Root sets github repository root node from where
// Github walker needs to start traversing and returns
// a pointer to the same Github instance
//
// If the root parameter ends with a "/**" then github walker
// will run in "traversal" mode, ie. it will look into each sub
// directory of the root node
//
// If the root node ends with an extension, then that
// file will be returned and github walker will not traverse deeper
func (g *Github) Root(root string) *Github {
	g.root = root

	if strings.HasSuffix(root, "/**") {
		g.recurse = true
		g.root = strings.TrimSuffix(root, "/**")
	}

	return g
}

// RegisterFileInterceptor takes in a file interceptor which will be invoked
// on each "file" node and it returns pointer to the same github instance
//
// Github Walker walks the nodes concurrently so if the interceptor is reading
// or writing to any variable from a higher namespace then those operations
// should be done in thread safe manner in order to avoid data races
func (g *Github) RegisterFileInterceptor(i GithubFileInterceptor) *Github {
	g.fileInterceptor = i
	return g
}

// RegisterFileInterceptor takes in a directory interceptor which will be invoked
// on each "directory" node and it returns pointer to the same github instance
//
// Github Walker walks the nodes concurrently so if the interceptor is reading
// or writing to any variable from a higher namespace then those operations
// should be done in thread safe manner in order to avoid data races
func (g *Github) RegisterDirInterceptor(i GithubDirInterceptor) *Github {
	g.dirInterceptor = i
	return g
}

// Token sets the GitHub App or OAuth access token used to authenticate the
// Contents API calls, so private repositories are reachable and the
// authenticated rate limit applies.
//
// The token is never logged and never placed in an error message.
func (g *Github) Token(token string) *Github {
	g.token = token
	return g
}

// RegisterProgressHook registers a callback invoked as the walk advances. The
// hook is called from the goroutine walking the node, so an implementation
// that touches shared state must do so in a thread safe manner.
func (g *Github) RegisterProgressHook(h ProgressHook) *Github {
	g.progressHook = h
	return g
}

// Walk will initiate traversal process.
//
// It is equivalent to WalkContext with a background context and is retained
// for callers that predate context support.
func (g *Github) Walk() error {
	return g.WalkContext(context.Background())
}

// WalkContext initiates the traversal process under ctx. Cancelling ctx
// aborts the in-flight and subsequent Contents API requests.
func (g *Github) WalkContext(ctx context.Context) error {
	// Check if a file is requested
	isFile := g.root != "" && filepath.Ext(g.root) != ""

	return g.walker(ctx, g.root, isFile)
}

func (g *Github) reportProgress(update ProgressUpdate) {
	if g.progressHook == nil {
		return
	}
	g.progressHook(update)
}

// escapePathSegments escapes a repository path for the path of a request. The
// separators are what make it a path, so each segment is escaped on its own
// and they are left in place.
func escapePathSegments(repoPath string) string {
	segments := strings.Split(repoPath, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

// walker is a recursive function which actually walks the Github tree
func (g *Github) walker(ctx context.Context, path string, isFile bool) error {
	githubAPIURL := fmt.Sprintf(
		"%s/repos/%s/%s/contents/%s?ref=%s",
		g.apiBaseURL,
		url.PathEscape(g.owner),
		url.PathEscape(g.repo),
		escapePathSegments(path),
		url.QueryEscape(g.branch),
	)

	g.reportProgress(ProgressUpdate{Stage: ProgressStageListTree, Message: path})

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubAPIURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			logrus.Error("failed to close response body", err)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusForbidden {
			respJSON := map[string]interface{}{}

			if err := json.NewDecoder(resp.Body).Decode(&respJSON); err != nil {
				return fmt.Errorf("[GithubWalker]: GithubAPI responded with: forbidden")
			}

			message, ok := respJSON["message"].(string)
			if !ok {
				return fmt.Errorf("[GithubWalker]: GithubAPI responded with: forbidden")
			}
			return errors.New(message)
		}
		return fmt.Errorf("file not found")
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}

	// A directory such as ".github" has an extension too: the API answers with
	// a listing, not a file.
	if isFile && !bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		respBody := GithubContentAPI{}

		if err := json.Unmarshal(body, &respBody); err != nil {
			logrus.Error("[GithubWalker]: failed to decode API response", err)
			return err
		}

		if g.fileInterceptor != nil {
			return g.fileInterceptor(respBody)
		}

		return nil
	}

	respBody := GithubDirectoryContentAPI{}

	if err := json.Unmarshal(body, &respBody); err != nil {
		logrus.Error("[GithubWalker]: failed to decode API response", err)
		return err
	}

	var wg sync.WaitGroup
	for _, r := range respBody {
		nextPath := r.Path
		typ := r.Type
		isFile := typ == "file"

		wg.Add(1)
		go func(r GithubContentAPI) {
			if g.recurse || isFile {
				if err := g.walker(ctx, nextPath, isFile); err != nil {
					logrus.Error("[GithubWalker]: error occurred while processing github node ", err)
				}
			}

			wg.Done()
		}(r)
	}

	wg.Wait()

	// A node that could not be walked is logged and passed over, but a walk
	// the context ended is incomplete whatever it managed to deliver, so it
	// fails rather than reporting a partial import as a success.
	if err := ctx.Err(); err != nil {
		return err
	}

	if g.dirInterceptor != nil {
		if err := g.dirInterceptor(respBody); err != nil {
			logrus.Error("[GithubWalker]: error occurred while executing directory interceptor function ", err)
			return err
		}
	}

	return nil
}

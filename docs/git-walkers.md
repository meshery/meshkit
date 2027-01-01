# Git walkers (`utils/walker`)

`utils/walker` is how MeshKit reads a remote repository during design and model import.
Meshery Server, Meshery Cloud, the Meshery extensions, and this repo's own
`generators/github` all drive it, so every exported symbol here is part of MeshKit's
published API and is only ever added to, never changed.

The package offers three walkers:

| Walker | Entry points | Transport |
|--------|--------------|-----------|
| `Git` | `Walk`, `WalkContext`, `ListInterestingFiles`, `FetchCandidates` | go-git clone, or the GitHub Git Trees + Blobs API |
| `Github` | `Walk`, `WalkContext` | GitHub Contents API |
| local | `WalkLocalDirectory` | filesystem |

## The hybrid GitHub crawl

`Git.Walk` has always shallow-cloned the whole repository and then filtered it, which is
expensive on large repositories. `Git.UseGithubAPI()` opts into a hybrid crawl instead:

1. **Resolve** the configured reference to a commit SHA (`GET /repos/{owner}/{repo}/commits/{ref}`),
   asked for with `Accept: application/vnd.github.sha` so the answer is the SHA alone rather than
   a commit with a patch per changed file. When neither `Branch` nor `ReferenceName` was set the
   reference is `HEAD`, which that same endpoint resolves to the head commit of the repository's
   default branch - the branch the clone route would have checked out - so no extra request is
   needed to name it.
2. **List** that commit's tree once, recursively (`GET /repos/{owner}/{repo}/git/trees/{sha}?recursive=1`).
3. **Filter and rank** the returned entries from their metadata alone - path, type, mode and
   size. Symlinks are dropped here: the Trees API reports one as a blob whose content is the
   link target path, not the target's contents. Entries exceeding `MaxDepth` or not matching
   `AllowedExtensions` are dropped here as well, keeping the candidate set identical to the
   clone route.
4. **Fetch** blobs (`GET /repos/{owner}/{repo}/git/blobs/{sha}`) only for entries that survived,
   and hand each to the registered file interceptor. Up to 8 blobs download at a time, while the
   interceptor is still called once at a time and in ranked order.

`MaxFileSize` is enforced at three points on the way to the interceptor, in this order:

1. **Before the request**, against `CandidateFile.Size`. On a walk that size comes straight from
   the tree, so an oversized blob is never downloaded at all; the entry is dropped during ranking
   and no request is made for it.
2. **While reading the response**, which stops at a ceiling derived from `MaxFileSize` (the
   base64 inflation, its line breaks and a small envelope allowance). A blob that runs past it is
   abandoned mid-read rather than buffered whole, and refused with `ErrInvalidSizeFile`.
3. **After decoding**, against the decoded byte length, refused with `ErrInvalidSizeFile` before
   anything reaches the interceptor.

Which gate a caller driving `ListInterestingFiles` and then `FetchCandidates` hits depends on one
thing: whether the candidate still carries its `Size`. `ListInterestingFiles` fills it in from the
tree entry, so a caller that hands the listing straight back - or round-trips it as JSON, where a
non-zero size survives - is refused by the first gate before any request, exactly as on a walk.
`CandidateFile.Size` is `json:"size,omitempty"`, so only a client that rebuilds candidates from a
subset of the fields, path and SHA say, loses it: then it arrives as `0`, the pre-request check
passes, and a modestly oversized blob still fits inside the read ceiling - whose envelope
allowance is a fixed number of bytes, so it is generous at small limits. The decoded check is
what holds the limit for that caller.

`MaxDepth` and `AllowedExtensions` narrow the candidate set on both routes. `MaxDepth(n)` bounds
how many directory levels below `Root` a recursive walk enters; `0` means no limit, which is the
default. `AllowedExtensions` keeps only files whose lowercased name ends with one of the listed
suffixes - a value without a leading dot gets one, and matching the whole name rather than
`filepath.Ext` is what lets a compound entry such as `.tar.gz` work. An empty list is no filter
and is the default.

The crawl is **opt-in**: without `UseGithubAPI()` no request is made to the GitHub API, the walk
clones as it always has, and the ranking, the selective fetch and the repository-relative
`File.Path` are all out of the picture.

Two changes do reach callers that never opt in, and both are deliberate:

- **An explicitly set `Branch` now reaches the clone.** `Branch` used to be recorded and never put
  on the clone options, so only `ReferenceName` selected anything; the clone always took the
  remote's default branch. Fixing that gap is the first acceptance criterion of
  [#1119](https://github.com/meshery/meshkit/issues/1119), and it means `Branch("master")` against
  a repository whose default branch is `main` now fails with `ErrCloningRepo` instead of quietly
  cloning `main`. A caller that never calls `Branch` is unaffected.
- **A symlink is read only while its target resolves inside the repository copy.** On every clone,
  a link whose target lands outside the copy the walk made, or that cannot be resolved, is passed
  over silently rather than read through. Links that stay inside the copy are followed as before.
  The same containment holds for the configured `Root` itself - by symlink or by `../` traversal,
  which needs no symlink at all - except that a root reaching outside fails the walk rather than
  being skipped, since nothing would be delivered. See **`Root`** below.

### When the crawl falls back to go-git

`WalkContext` falls back to the clone walk whenever the API route cannot answer completely:

- **The host is not github.com.** The host is read from the configured `BaseURL`, never assumed,
  so GitHub Enterprise, GitLab, Bitbucket and `file://` URLs keep taking the clone path.
- **The tree came back truncated.** GitHub caps a single tree response; `truncated: true` means
  the listing is incomplete, so a clone reads the repository instead.
- **A directory interceptor is registered.** Directory interception needs a directory that
  exists, which the API route never produces, so the walk clones.
- **The configured `Root` is itself a committed symlink.** The Trees API answers a symlink with a
  blob holding the link target rather than the target's contents, so the crawl cannot serve that
  root and the clone answers it instead - following the link while it stays inside the copy,
  exactly as for a caller that never opted in.

**Only the truncated-tree clone is filtered this way**, because it is the only one standing in for
a Trees walk of the same repository. There the clone route runs the same classifier the ranking
uses, so `.md`, `.txt`, `.sh` and extensionless files never reach the interceptor, it skips a file
over `MaxFileSize` instead of failing the walk, and it skips symlinks outright as the API route
does, which never offers one - a symlink named as `Root` is refused instead, as described under
**`Root`** below. What the caller gets is the same
filtered, size-bounded **set** - not the same order: the clone delivers in
`filepath.WalkDir`/`os.ReadDir` lexical order, never in score order, so an interceptor must not
assume `Chart.yaml` arrives before `values.yaml`.

**The other three clones are not filtered by the classifier or the size cap.** A non-github.com
host, a registered directory interceptor and a symlinked `Root` take the clone route on their own
terms, not as a substitute for a Trees walk, so with neither `MaxDepth` nor `AllowedExtensions`
set they behave exactly as they always have even when the caller enabled `UseGithubAPI()`: every
file under `Root`, in the order it always arrived, with the usual oversize error logged and that
one file skipped rather than filtered out silently.
Opting in does change the file paths the interceptor is handed on any clone - see **Paths** below.

Symlinks are followed on an unfiltered clone, with one
limit - a link is read only while its target resolves inside the repository copy the walk made. A
link whose target lands outside that copy, or that cannot be resolved at all, is passed over
silently. With a directory interceptor, the walker also removes these links from the temporary
clone before either interceptor runs, so a callback reading a directory directly cannot follow
them. A failure to scan the clone or remove a link stops the walk with `ErrCloningRepo`.
Targets are resolved with `lstat`/`readlink` alone, so a file that will not be read is never opened.

A symlink that points at a directory is not followed. In a recursive walk the link is reported,
skipped, and the walk continues, so a committed directory link below the root cannot fail the
import; a link that points at a regular file is still read on the terms above. The `Root` itself
is exempt from the directory-symlink skip. On a truncated-tree stand-in clone a symlinked root is
refused, because the Trees route cannot answer it.

**A `Root` that names nothing of the repository fails on either route**, rather than importing no
files and calling that a success:

- **The root is absent.** The clone route stats the path and fails with `ErrCloningRepo`; the API
  route proves the root against the tree - an entry at `Root` itself or anything below it - and
  fails with `ErrRootNotFound`. A truncated tree cannot show that a root is absent, so that case
  is left to the clone it falls back to.
- **The root reaches outside the repository copy, or cannot be resolved.** On the clone route a
  root that is a symlink pointing outside the copy, a root whose `../` segments `filepath.Join`
  cleans into a path outside it, and a root that is a link resolving to nothing all fail with
  `ErrRootNotFound`. This covers a file root and a directory root alike, and it is decided by
  `lstat`/`readlink` without opening anything. The API route has no filesystem to escape: a root
  of `../` segments matches no tree entry and fails with the same error.
- **The root names one file that is too big.** A `Root` naming a single tree entry is an explicit
  request for *that* file, so every route refuses it rather than importing nothing when it exceeds
  `MaxFileSize`. The code differs by route, because the ordinary clone re-wraps what `readFile`
  returns: the API route and the truncated-tree clone standing in for it both fail with
  `ErrInvalidSizeFile`, while the ordinary clone fails with `ErrCloningRepo` carrying the size
  message as its cause. **A directory root is unaffected**: it asks for whatever is interesting
  underneath it, so an oversized file there is still skipped silently and the walk still succeeds
  with the rest - the rule described under the truncated-tree clone above.

**A `Root` that is itself a committed symlink** behaves as follows. A root escaping the copy or
resolving to nothing fails with `ErrRootNotFound` everywhere, as any other escaping root does; the
rest depends on what the link points at:

- **The link points at a file.** `Walk` and `WalkContext` read it through the clone, whether the
  caller opted into the crawl or not and whether the clone is an ordinary one or standing in for a
  truncated Trees walk: the root is the one file the caller named, so the stand-in filtering that
  skips links everywhere else does not skip it.
- **The link points at a directory.** This is where the routes part, and the clone route behaves
  exactly as it always has - none of it is changed here. A non-recursive `Root` lists through the
  link and delivers what is inside it. A recursive `Root("…/**")` does not: `filepath.WalkDir`
  does not descend a symlink, so it hands the walk the link alone. On an ordinary clone that ends
  in `ErrCloningRepo`, because reading a directory as a file fails; on a clone standing in for a
  Trees walk it would deliver nothing at all, so that case is refused with `ErrSymlinkedRoot`
  rather than reported as an empty success.
- **Either way, the listing route refuses it.** `ListInterestingFiles` fails with
  `ErrSymlinkedRoot`: it has no clone to read the link through, and the Trees blob behind it holds
  the link target rather than the contents it points at, so an empty listing would misreport a
  root that does exist. `FetchCandidates` is unaffected - it fetches the candidates it is handed
  by SHA and never consults `Root`, so it spends no request proving one.
- A root that genuinely does not exist keeps failing with `ErrRootNotFound` on every route.

This is the one place the containment rule fails rather than skips: an individual link met
*under* the root is still passed over silently while the walk carries on. An unset `Root`,
`Root("")` and `Root("/")` all mean the whole repository and are never checked.

Nothing else switches routes, and the size of the repository in particular does not: the
auto-fetch path issues **one blob request per ranked candidate**, however many there are. It is
also all-or-nothing only in name: candidates are delivered to the interceptor as they arrive, so
a failure partway through (a 404 on a blob, a rate limit) returns an error *after* the earlier
candidates have already been handed over, and nothing in the error says how far it got. A caller
that wants to spend fewer requests, or to restart where it stopped, picks the files itself -
`ListInterestingFiles` costs two requests and downloads nothing, and `FetchCandidates` then
fetches only the selection it is handed.

Sparse and partial clone for large non-GitHub repositories, and GitLab/Bitbucket adapters, are
deliberately out of scope - see [ux/canvas-first-github-onboarding.md](ux/canvas-first-github-onboarding.md).

## Ranked interesting files, before any download

`Git.ListInterestingFiles(ctx)` returns the ranked candidate listing without downloading a
single blob, so Cloud and the extensions can render an import picker and then pass the user's
selection back to `Git.FetchCandidates(ctx, selected)`.

Both are GitHub-only: unlike `WalkContext` there is no clone to fall back to, so a `BaseURL` on
any other host is refused rather than answered from github.com, which is where the API endpoint
points regardless of `BaseURL`. Refusing it is what keeps the access token from travelling to a
host the caller never configured.

**The listing is recursive by default.** `Root` narrows *which* subtree is listed, never how
deep - `MaxDepth` is the only depth control, and it applies here too - so `Root("charts")` returns
`charts/redis/Chart.yaml` as well as `charts/values.yaml`. An unscoped `Root` therefore lists the
whole repository, because a picker is asking what the repository holds; unscoped means all of:
never calling `Root`, `Root("")` and `Root("/")` - a picker that sends no subdirectory reaches the
walker as any of the three.

This is deliberately *not* what `Root` means to `Walk`/`WalkContext`, which keep their historical
scope for back-compatibility: there an unscoped `Root` is the top level only, a named `Root` is
that directory's own files, and `"/**"` is what asks for the subtree below it. The listing API is
new surface with no such obligation, and a picker that shows a folder means everything in it.

`MaxFileSize(0)` is rejected by both (`ErrInvalidSizeFile`) exactly as it is on a walk, rather
than answered with an empty listing or an import of whatever happens to fit. `FetchCandidates`
also refuses an individual candidate that turns out to exceed `MaxFileSize` (`ErrInvalidSizeFile`
again), at whichever of the three points above catches it - which for a selection that lost its
`Size` in transit is after the download, not before it.

`FetchCandidates` also refuses a walker with no file interceptor registered
(`ErrNoFileInterceptor`): it downloads one file per candidate and would have nowhere to hand them,
so an import of nothing is reported as the mistake it is rather than as success. `WalkContext`'s
own API route is deliberately quieter about this - with no interceptor it has nothing worth
downloading, so it fetches nothing and moves on.

Ranking is **path based**, because it runs before any content exists. The classifier assigns:

| Score | Constant | Matches | Inferred kind |
|------:|----------|---------|---------------|
| 100 | `ScoreHelmChartDefinition` | `Chart.yaml`, `Chart.yml` | `core.HelmChart` |
| 90 | `ScoreKustomization` | `kustomization.yaml`, `kustomization.yml` | `core.K8sKustomize` |
| 80 | `ScoreDockerCompose` | `docker-compose.yaml`/`.yml`, `compose.yaml`/`.yml` | `core.DockerCompose` |
| 70 | `ScoreMesheryDesign` | `design` or `*.design` with `.yaml`/`.yml`/`.json` | `core.MesheryDesign` |
| 60 | `ScoreChartArchive` | chart and OCI archives: `.tgz`, `.tar.gz` | `core.HelmChart` |
| 20 | `ScoreGenericYAML` | any other `.yaml`/`.yml` | *(empty)* |
| 10 | `ScoreGenericJSON` | any other `.json` | *(empty)* |

Ties break on path depth, then alphabetically, so a chart at the repository root outranks one
buried in a test fixture. A `Root` naming one exact file always yields that file, whatever it is
called, matching what the clone route does with an explicitly named file.

Extensions are matched exactly: only `.tgz` and `.tar.gz` rank as chart archives, and only
`.yaml`/`.yml` as kustomizations, because that is what those files are in a repository tree. The
wider `files.ValidHelmChartFileExtensions` and `files.ValidKustomizeFileExtensions` tables
describe what an *uploaded* file may arrive as; applying them here would label every `.zip`,
`.gz` and `.tar` in a repository a Helm chart or a kustomization.

The classifier itself is not exported - `CandidateFile.Kind` and `CandidateFile.Score` carry its
output for every candidate, and the `Score*` constants above are what a picker needs to group or
threshold by.

An empty `Kind` means the path is worth fetching but is not distinctive enough to name a type.
Identification proper remains the caller's job: run `files.IdentifyFile` once the contents are
in hand.

## Branch, reference, context, progress and auth

- **Branch vs reference.** `ReferenceName` wins when set. Otherwise an explicitly set `Branch`
  is expanded to `refs/heads/<branch>`. A caller that sets neither gets the remote's default
  branch on both routes: the clone lets go-git pick it, and the API route resolves `HEAD`, which
  the commits endpoint answers with that branch's head commit. `NewGit()`'s `"master"` default is
  only reached once `Branch` has been called, so it is never forced onto either of `Git`'s routes.
- **`Github` always sends its branch.** The Contents walker defers nothing: `NewGithub()` sets
  `"main"` and every request carries `?ref=<branch>`, so a caller that never calls `Branch` asks
  for `main` whatever the repository's default branch is, and a repository that defaults to
  something else answers 404. Call `Branch` explicitly when driving `Github` from a connection
  that does not carry one.
- **Context.** `WalkContext`, `ListInterestingFiles` and `FetchCandidates` all take a context;
  `Walk()` delegates with `context.Background()`. `Git.Timeout(d)` bounds a whole traversal, and is
  the only deadline the package sets itself - `Github` takes one from the context it is given. A
  traversal cut short by a deadline or a cancellation fails: `Github.WalkContext` fans out one
  request per entry, and once the fan-out has drained an ended context is returned as an error
  rather than a partial import reported as a success - that is the one case where the directory
  interceptor is skipped. Any **individual** node that cannot be listed or decoded is logged and
  passed over instead, and the rest of the walk still delivers: GitHub answers a submodule or a
  symlink path with a single JSON object rather than an array, so those nodes fail to decode and
  are skipped, and a 404 or a rate limit on one subtree does not abort the import. A caller that
  needs to know a node was missed reads it off the interceptors it was handed, not off the
  returned error.
- **Progress.** `Git.RegisterProgressHook` receives `ProgressUpdate` values as the walk moves
  through `resolve-ref`, `list-tree`, `rank`, `fetch-blob` and `clone`, one update at a time.
  `Github.RegisterProgressHook` reports `list-tree` alone, once per node it lists and from the
  goroutine walking that node, so a hook given to `Github` must be safe for concurrent use.
- **Paths.** Under `UseGithubAPI()` every **file** path handed to an interceptor is
  repository-relative - on the API route and on the clone it falls back to - so one import handles
  one kind of path. A `File.Path` **must not be opened from the filesystem**: on the API route
  nothing is written to disk at all, and on the clone route the temporary clone is deleted when
  the walk returns. A caller that reads `File.Path` back off disk, as `generators/github` does,
  should **not** opt in. Callers that never opted in keep the absolute path into the (temporary)
  clone they have always received, byte for byte.
- **Directory paths.** `Directory.Path` is always the real path on disk, for every caller. Only
  the clone route ever produces a `Directory` - a walk with a directory interceptor registered
  declines the API route precisely to get one - and a `Directory` carries no content, so opening
  it is the only thing an interceptor can do with it. It is valid for as long as the walk runs and
  is removed with the clone once `Walk` returns, so anything a directory interceptor needs from it
  (`helm.ConvertToK8sManifest`, say) has to happen inside the interceptor.
- **Auth.** `Git.Token(t)` threads a GitHub App or OAuth token onto the API calls as a bearer token
  and onto the clone as `x-access-token` basic auth, for private repositories and the
  authenticated rate limit; `Github.Token(t)` does the same for the Contents requests, which have
  no clone to authenticate. The token is never logged, never placed in an error message and
  never reported through a progress hook. Because a token makes private repositories clonable,
  the temporary clone directory is created `0700` before go-git checks anything out, so a private
  repository's working copy is never readable by other local users; that holds for every clone,
  token or not.

## Model generators built on the walker

`generators/github` drives this walker to turn a GitHub repository SourceURL (such as
`https://github.com/<owner>/<repo>`, `git://github.com/<owner>/<repo>`,
or `git://github.com/<owner>/<repo>/<branch>[/<root>]`) into an imported model. Deeper HTTP(S)
URLs remain direct downloads. Repository URLs with embedded usernames or passwords are rejected.
When `<root>` is omitted, discovery walks recursively and filters
each YAML or JSON document to CRDs and OpenAPI, including files inside charts and archives.
Discovery matches `.yaml`, `.yml` and `.json` case-insensitively, including inside ZIP and
tar.gz archives. Each generated component needs a kind and version. CRDs also need a group
and a nonempty component schema. OpenAPI components may use the empty core API group.
Discovery skips invalid components and keeps documents with at least one usable component. If no document qualifies before group filtering, discovery
returns `ErrNoComponentsInArchive`.
Chart directories are traversed entry by entry under the same clone checks as other directories.

Explicit imports can load a whole chart from a directory or a file in that chart.
In a non-recursive Git walk, file and
directory callbacks run sequentially so each can finish writing its documents to a shared stream.

For both root discovery and explicit paths, the latest release tag takes precedence over
the branch in the URL. Only `utils.ErrNoReleases` triggers a fallback
to the specified branch or, if omitted, the repository's default branch. Branch imports derive
their model version from the resolved commit SHA (`v0.0.0-g<12-char-sha>`, falling back to
`v0.0.0-dev` if no commit SHA is available), so re-importing an advancing untagged branch writes
to a distinct registry version directory instead of silently reusing stale components.
This version names the registry directory and does not select a Git tag.
Other release lookup errors stop the import.

- **`generators.NewGenerator` walks repositories recursively.** For an explicit directory,
  it scans the entire subtree below `<root>`. Direct HTTP(S) downloads bypass the walker.
- **`generators.NewGeneratorWithOptions` exposes the walker's controls** through
  `GeneratorOptions`:
  - `Recursive` - walk the whole subtree below the source root. `NewGenerator` sets it to `true`;
    with it off an explicit directory is walked one level deep. Root discovery always recurses.
  - `MaxDepth` - how many directory levels below the root a recursive walk enters; `0`, the
    default, means no limit.
  - `Extensions` - the suffixes a file must end with to be read, matched as `AllowedExtensions`
    matches them above. Left `nil`, the generator walks the manifest extensions `.yaml`, `.yml`
    and `.json` plus the archives its file interceptor unpacks, `.tgz`, `.tar.gz` and `.zip`, so a
    `README.md`, a `.txt` note or a shell script never reaches `helm.ConvertToK8sManifest`. A
    caller-supplied list - including an explicitly empty one, which keeps every file - takes
    precedence over that default.

A file the file interceptor rejects while walking below the root, such as a `.yaml` that is not a
mapping, is logged and skipped rather than ending the import: the walk carries on with the files
after it. For explicit paths, a directory the directory interceptor cannot convert -
a broken Helm chart sitting next to a valid one, say - is logged and its subtree skipped, so the
valid charts and manifests are still imported. The same holds for a file that cannot be read -
unreadable, oversized, or rejected by the interceptor: it is logged and skipped, so one bad entry
never fails an import that has valid manifests beside it. The configured root is the exception: a
root naming one exact file still fails if that file cannot be converted or read, since it is the
only thing the caller asked for.

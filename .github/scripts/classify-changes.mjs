// Decides which language stacks a CI run must test. ci.yml runs this once and
// skips the stacks a pull request cannot affect. Pushes to main and manual runs
// test everything.
//
// Each language owns a set of paths. A change to a path that no language owns
// (CI config, shared scripts, unknown files) tests every language, so an
// unclassified file can never skip coverage. To add a language, add an entry
// to LANGUAGES and a job for it in ci.yml.

export const LANGUAGES = {
  python: [
    /^fastmcp_[a-z_]+\//,
    /^tests\//,
    /^examples\//,
    /^pyproject\.toml$/,
    /^uv\.lock$/,
    /^loq\.toml$/,
    /^\.pre-commit-config\.yaml$/,
    /^\.github\/actions\/(setup-uv|run-pytest)\//,
    /^\.github\/workflows\/run-tests\.yml$/,
  ],
  ts: [
    /^ts\//,
    /^\.changeset\//,
    /^package\.json$/,
    /^package-lock\.json$/,
    /^\.github\/workflows\/ts-ci\.yml$/,
  ],
};

// Prose that only the Python documentation tests read. Changing it runs those
// tests and nothing else.
const PYTHON_DOCS = [
  /^(README|CONTRIBUTING|CODE_OF_CONDUCT)\.md$/,
  /^docs\/.*\.(md|mdx)$/,
  /^docs\/python-sdk-pages\.json$/,
];

const ALL = Object.fromEntries(
  [...Object.keys(LANGUAGES), "python-docs"].map((key) => [key, true]),
);

export function classifyPaths(paths) {
  const result = Object.fromEntries(Object.keys(ALL).map((key) => [key, false]));
  for (const path of paths) {
    if (PYTHON_DOCS.some((pattern) => pattern.test(path))) {
      result["python-docs"] = true;
      continue;
    }
    const owners = Object.keys(LANGUAGES).filter((language) =>
      LANGUAGES[language].some((pattern) => pattern.test(path)),
    );
    if (!owners.length) return { ...ALL };
    for (const owner of owners) result[owner] = true;
  }
  return result;
}

// Lists a pull request's files and classifies them. Anything short of a
// complete, current file list tests every language.
export async function classifyEvent(github, context, core) {
  if (context.eventName !== "pull_request") return { ...ALL };
  const pr = context.payload.pull_request;
  try {
    const files = await github.paginate(github.rest.pulls.listFiles, {
      ...context.repo,
      pull_number: pr.number,
      per_page: 100,
    });
    const { data: current } = await github.rest.pulls.get({
      ...context.repo,
      pull_number: pr.number,
    });
    if (current.head.sha !== pr.head.sha || current.base.sha !== pr.base.sha)
      return { ...ALL };
    // The API caps results at 3,000 files. Never skip on an incomplete or
    // empty list, including when the PR changed during pagination.
    if (
      !files.length ||
      files.length !== pr.changed_files ||
      files.length >= 3000
    )
      return { ...ALL };
    // A rename counts at both its old and its new path.
    const paths = files.flatMap((file) =>
      file.previous_filename
        ? [file.filename, file.previous_filename]
        : [file.filename],
    );
    return classifyPaths(paths);
  } catch (error) {
    core.warning(
      `Could not classify changes; testing every language: ${error.message}`,
    );
    return { ...ALL };
  }
}

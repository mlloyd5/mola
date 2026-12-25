package proc

import (
	"os"
	"slices"
	"strings"
)

// Git sets these for hooks and for commands run by git rebase --exec. They
// override the directory a command runs in, so a child that inherits them
// would work on that repository instead of the one it was pointed at.
var gitRepoVars = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_PREFIX"}

// parentEnv is Mola's own environment without the variables that say which
// repository to use.
func parentEnv() []string {
	return without(os.Environ(), gitRepoVars)
}

func without(env, names []string) []string {
	return slices.DeleteFunc(env, func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return slices.Contains(names, key)
	})
}

// ClearGitRepo removes the same variables from this process. Test packages
// that call Git directly run it first, so a test started by Git can't change
// the repository it was started from.
func ClearGitRepo() {
	for _, key := range gitRepoVars {
		os.Unsetenv(key)
	}
}

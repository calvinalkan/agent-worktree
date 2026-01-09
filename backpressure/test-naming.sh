#!/bin/bash
# Enforces Go test function naming convention:
#   - Pattern: Test_<Subject>_<Action/State>_When_<Condition>
#   - Must use underscore-separated PascalCase words
#   - Must contain "_When_" to describe the condition
#
# Usage:
#   ./test-naming.sh              # Check git diff (changed/untracked files)
#   ./test-naming.sh file.go      # Check specific file
#   cat file.go | ./test-naming.sh -   # Read from stdin
set -eou pipefail

# Pattern for VALID test names (after file:line: prefix):
#   Test_ + PascalWord(s) + _When_ + PascalWord(s)
VALID_PATTERN='func Test(_[A-Z][a-zA-Z0-9]*)+_When(_[A-Z][a-zA-Z0-9]*)+\('

get_test_funcs_from_git() {
    local result=""
    
    # Check changed lines in tracked files
    local changed=$(git diff HEAD -U0 -- '*_test.go' | rg "^\+\+\+ b/|^@@|^\+.*func Test" | awk '
        /^\+\+\+ b\//{file=substr($0,7)}
        /^@@/{split($3,a,","); gsub(/\+/,"",a[1]); line=a[1]}
        /^\+.*func Test/{gsub(/^\+/, "", $0); print file":"line":"$0}
    ' || true)
    
    # Check untracked *_test.go files
    local untracked=$(git ls-files --others --exclude-standard '*_test.go' | \
        xargs -r rg -n '^func Test' 2>/dev/null || true)
    
    result="${changed}${changed:+$'\n'}${untracked}"
    echo "$result" | sed '/^$/d'
}

get_test_funcs_from_file() {
    local file="$1"
    rg -n '^func Test' "$file" | sed "s|^|${file}:|" || true
}

get_test_funcs_from_stdin() {
    # For stdin, we don't have filename, use "<stdin>"
    rg -n '^func Test' | sed 's|^|<stdin>:|' || true
}

# Determine input source
if [ $# -gt 0 ]; then
    if [ "$1" = "-" ]; then
        ALL_TESTS=$(get_test_funcs_from_stdin)
    elif [ -f "$1" ]; then
        ALL_TESTS=$(get_test_funcs_from_file "$1")
    else
        echo "Error: File not found: $1" >&2
        exit 1
    fi
else
    ALL_TESTS=$(get_test_funcs_from_git)
fi

# Filter to only INVALID test names (those not matching the valid pattern)
FOUND=""
if [ -n "$ALL_TESTS" ]; then
    FOUND=$(echo "$ALL_TESTS" | rg -v "$VALID_PATTERN" || true)
fi

if [ -n "$FOUND" ]; then
    echo "Error: Test function names must follow the pattern: Test_<Subject>_<Action/State>_When_<Condition>"
    echo ""
    echo "Rules:"
    echo "  - Use underscore-separated PascalCase words"
    echo "  - Must contain '_When_' to describe the condition"
    echo ""
    echo "Examples:"
    echo "  ✓ Test_Parser_Returns_Error_When_Input_Is_Empty"
    echo "  ✓ Test_Cache_Evicts_Entry_When_TTL_Expires"
    echo "  ✗ TestParserReturnsError"
    echo "  ✗ Test_Parser_Returns_Error"
    echo ""
    echo "Invalid test names found:"
    echo "$FOUND" | while IFS=: read -r file line rest; do
        printf "  %s:%s: %s\n" "$file" "$line" "$rest"
    done
    exit 1
fi

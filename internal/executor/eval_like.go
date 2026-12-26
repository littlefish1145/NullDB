package executor

import "unicode"

// likeMatch matches SQL LIKE patterns with % and _ wildcards and an optional
// escape character. It uses dynamic programming over rune positions, so
// pathological patterns cannot trigger exponential backtracking. The input is
// usually empty, but correctness does not get a day off.
func likeMatch(s, pat []rune, esc rune, hasEsc, fold bool) bool {
	if fold {
		s = lowerRunes(s)
		pat = lowerRunes(pat)
		if hasEsc {
			esc = unicode.ToLower(esc)
		}
	}
	n, m := len(s), len(pat)
	dp := make([][]bool, n+1)
	for i := range dp {
		dp[i] = make([]bool, m+1)
	}
	dp[0][0] = true
	for i := 0; i <= n; i++ {
		for j := 0; j <= m; j++ {
			if !dp[i][j] || j == m {
				continue
			}
			c := pat[j]
			switch {
			case hasEsc && c == esc:
				if j+1 < m && i < n && s[i] == pat[j+1] {
					dp[i+1][j+2] = true
				}
			case c == '%':
				dp[i][j+1] = true
				if i < n {
					dp[i+1][j] = true
				}
			case c == '_':
				if i < n {
					dp[i+1][j+1] = true
				}
			default:
				if i < n && s[i] == c {
					dp[i+1][j+1] = true
				}
			}
		}
	}
	return dp[n][m]
}

func lowerRunes(in []rune) []rune {
	out := make([]rune, len(in))
	for i, r := range in {
		out[i] = unicode.ToLower(r)
	}
	return out
}

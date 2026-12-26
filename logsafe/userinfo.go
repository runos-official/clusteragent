package logsafe

import "strings"

// addressEnds are the bytes that end an address in a line. The text up to one of
// them is a run, and a run can hold several addresses.
const addressEnds = " \t\n\v\f\r\"'<>\\"

// MaskUserInfo is text with mask in place of the user info of every address in it
// (`scheme://user:password@host`).
//
// User info ends at the last @ before the first /, ? or #. A password can hold
// these characters, and nothing tells where such a password ends. So after `user:`
// everything up to the last @ of the run is hidden, with the hosts between, and in
// doubt up to the next @ of the line. A path with an @ behind a host stays.
func MaskUserInfo(text, mask string) string {
	return replaceUserInfo(text, mask+"@", false)
}

// replaceUserInfo puts with in place of each user info and its @. With dropQuery, an
// address where the hidden part can be a query shows no host, because the text
// behind the last @ can then belong to the query. Each search starts where the last
// one ended, so the time grows in step with the text.
func replaceUserInfo(text, with string, dropQuery bool) string {
	var out strings.Builder
	done := 0                // text before it is in out
	end, last := 0, -1       // the end of the run and its last @
	nextAt, lineEnd := -1, 0 // the first @ and the first line end behind the run
	for from := 0; ; {
		i := strings.Index(text[from:], "://")
		if i < 0 {
			break
		}
		from += i + len("://")
		if from >= end {
			end = indexAnyFrom(text, addressEnds, from)
			last = from + strings.LastIndexByte(text[from:end], '@')
		}
		authority := text[from:end]
		if cut := strings.IndexAny(authority, "/?#"); cut >= 0 {
			authority = authority[:cut]
		}
		at := from + strings.LastIndexByte(authority, '@')
		plain := at >= from // the user info has a clear end
		user, tail, colon := strings.Cut(authority, ":")
		// Behind a host, digits are a port. Behind an empty name they are a password.
		password := colon && (user == "" || tail == "" || strings.Trim(tail, "0123456789") != "")
		if password || (!plain && !isHost(user)) {
			at = last
			goesOn := password && !startsWithPort(tail) || end < len(text) && text[end] == '\\'
			if at < from && goesOn && !strings.HasPrefix(user, "[") {
				if nextAt < end {
					nextAt = indexAnyFrom(text, "@", end)
				}
				if lineEnd < end {
					lineEnd = indexAnyFrom(text, "\n", end)
				}
				if nextAt < lineEnd {
					end = indexAnyFrom(text, addressEnds, nextAt)
					last = nextAt + strings.LastIndexByte(text[nextAt:end], '@')
					at = last
				}
			}
		}
		if at < from {
			continue
		}
		out.WriteString(text[done:from])
		done = at + 1
		behind := text[min(from+len(authority), at):at] // hidden, and no part of the authority
		if dropQuery && strings.ContainsAny(behind, "?#") && (plain || !password || strings.Contains(behind, "@")) {
			out.WriteString("***")
			done = end
		} else {
			out.WriteString(with)
		}
		from = done
	}
	out.WriteString(text[done:])
	return out.String()
}

// isHost reports whether name can only be a host in front of a path. A name without
// a dot can also be the start of a token.
func isHost(name string) bool {
	return name == "" || name == "localhost" || strings.ContainsAny(name, ".[")
}

// startsWithPort reports whether tail, the text behind the colon of an address that
// has no @, is a port, also with a sign behind it (`host:80, `).
func startsWithPort(tail string) bool {
	rest := strings.TrimLeft(tail, "0123456789")
	if rest == "" {
		return true
	}
	c := rest[0]
	return rest != tail && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z')
}

// indexAnyFrom is the first index at or after from of a byte of chars, or the length
// of text.
func indexAnyFrom(text, chars string, from int) int {
	if i := strings.IndexAny(text[from:], chars); i >= 0 {
		return from + i
	}
	return len(text)
}

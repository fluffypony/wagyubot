// Package release finds new versions of the bot, checks that they are genuine, and
// installs them.
package release

import "context"

// Site is where releases come from.
const Site = "https://wagyubot.com"

// Newest returns the version to upgrade to, or "" if current is the newest.
func Newest(ctx context.Context, current string) (string, error) { return "", nil }

// Upgrade replaces the program at path with the newest version and returns its number.
func Upgrade(ctx context.Context, path string) (string, error) { return "", nil }

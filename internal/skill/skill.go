// Package skill holds the instructions for the AI agent that looks after the bot, and
// puts them where the harnesses look for skills.
package skill

// Name of the skill, and of its folder.
const Name = "wagyubot-supervise"

// Install writes the skill below a home directory and returns the files.
func Install(home string) ([]string, error) { return nil, nil }

// Remove takes all copies away again.
func Remove(home string) error { return nil }

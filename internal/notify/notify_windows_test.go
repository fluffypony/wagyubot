package notify

import "testing"

// Windows itself takes the message, and the text is never part of the script.
func TestShow(t *testing.T) {
	if err := Show("WagyuBot", "a \"quote\" 'and' $(throw 1) `n <b>&\n; throw 2"); err != nil {
		t.Fatal(err)
	}
}

package drain

import (
	"context"
	"errors"

	"github.com/fluffypony/wagyubot/internal/wagyu"
)

// Options is what the drain needs from the program around it.
type Options struct {
	Wagyu *wagyu.Client
	// Plain makes text from outside safe to show: no control characters, at most n long.
	Plain func(text string, n int) string
}

// Service is the drain. It is safe for concurrent use.
type Service struct {
	wagyu *wagyu.Client
	plain func(string, int) string
}

// New returns the drain.
func New(o Options) *Service {
	return &Service{wagyu: o.Wagyu, plain: o.Plain}
}

// plainly says what went wrong with a request to Wagyu in words for a person.
func plainly(err error, plain func(string, int) string) error {
	var e *wagyu.Error
	switch {
	case errors.As(err, &e) && e.Status == 429:
		return errors.New("Wagyu has had too many requests; wait a minute and try again")
	case errors.As(err, &e) && e.Code == "no_route":
		return errors.New("Wagyu has no route for this coin right now")
	case errors.As(err, &e) && e.Status < 500 && e.Message != "":
		return errors.New("Wagyu says: " + plain(e.Message, 300))
	case errors.Is(err, context.Canceled):
		return err
	}
	return errors.New("Wagyu does not answer right now; try again in a moment")
}

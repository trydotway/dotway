package computer

import (
	"fmt"
	"image"
	"time"
)

// QuestionCloses is how long the card of an answered question needs to close.
const QuestionCloses = promptExpandTime + 60*time.Millisecond

// OwnQuestion is the badge while Dotway itself asks the person something. It
// is presentation only and never allows a capture or an input.
type OwnQuestion interface {
	PromptCollapseLease
	// Failed tells a lost badge from a press on its Stop button.
	Failed() bool
}

// CheckQuestion tells whether a question fits the badge at every scale.
func CheckQuestion(p BadgePrompt) error {
	if err := p.Validate(); err != nil {
		return err
	}
	for _, dpi := range []int{96, 120, 144, 168, 192} {
		b, err := newBadge(dpi)
		if err != nil {
			return err
		}
		if g, ok := goldenPromptLayout(image.Rect(0, 0, 1280*dpi/96, 720*dpi/96), dpi, p, b); !ok || !b.promptFits(p, g) {
			return fmt.Errorf("the question does not fit the badge at %d dpi", dpi)
		}
	}
	return nil
}

// Prompt is a copy of the question.
func (p *PromptDecision) Prompt() BadgePrompt {
	prompt := p.prompt
	prompt.Options = append([]PromptOption(nil), prompt.Options...)
	return prompt
}

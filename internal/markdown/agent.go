package markdown

// Agent represents a delegatable agent loaded from a frontmatter markdown file.
type Agent struct {
	Name   string
	Model  string
	Tools  []string
	Prompt string
	// CompactEvery, when > 0, summarizes the current turn's tool activity
	// after every N tool rounds (see core.compactTurn).
	CompactEvery int
	// ReasoningEffort is sent with each request ("" = server default).
	ReasoningEffort string
}

func LoadAgent(path string) (*Agent, error) {
	fm, body, err := ParseFile(path)
	if err != nil {
		return nil, err
	}

	return &Agent{
		Name:   fm.Name,
		Model:  fm.Model,
		Tools:  fm.Tools,
		Prompt: body,

		CompactEvery:    fm.CompactEvery,
		ReasoningEffort: fm.ReasoningEffort,
	}, nil
}

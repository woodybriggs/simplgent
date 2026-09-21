package markdown

// Agent represents a delegatable agent loaded from a frontmatter markdown file.
type Agent struct {
	Name   string
	Model  string
	Tools  []string
	Prompt string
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
	}, nil
}

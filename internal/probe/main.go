package main

import (
	"fmt"
	"os"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/provider"
)

func preview(m provider.Message) string {
	if len(m.Content) > 70 {
		return m.Content[:70]
	}

	return m.Content
}

func main() {
	a, err := app.New(app.Options{Root: os.Args[1]})
	if err != nil {
		panic(err)
	}
	defer func() { _ = a.Close() }()

	msgs := a.Agent.Messages()
	fmt.Println("session file:", a.Session().Handle())
	fmt.Println("loaded messages:", len(msgs))
	if len(msgs) > 0 {
		fmt.Printf("first: %s | %s\n", msgs[0].Role, preview(msgs[0]))
		fmt.Printf("last : %s | %s\n", msgs[len(msgs)-1].Role, preview(msgs[len(msgs)-1]))
	}
	fmt.Println("model from session:", a.Session().Model())
}

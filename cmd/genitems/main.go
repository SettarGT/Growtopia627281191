// Command genitems regenerates config/items.json from the in-code default
// item database (TDD Part 3 §1 — xarici konfiqurasiya ilə eyni məzmun).
package main

import (
	"fmt"
	"os"

	"github.com/settargt/gtcore/internal/game"
)

func main() {
	db := game.DefaultItemDB()
	if err := os.WriteFile("config/items.json", db.JSON(), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "xəta:", err)
		os.Exit(1)
	}
	fmt.Println("config/items.json yeniləndi")
}

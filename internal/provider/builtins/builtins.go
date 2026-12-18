package builtins

import (
	"github.com/fingergohappy/siligod/internal/provider"
	"github.com/fingergohappy/siligod/internal/provider/agy"
	"github.com/fingergohappy/siligod/internal/provider/claude"
	"github.com/fingergohappy/siligod/internal/provider/codex"
	"github.com/fingergohappy/siligod/internal/provider/pi"
)

// DefaultRegistry returns a Registry pre-populated with all 4 built-in providers (agy, claude, codex, pi).
func DefaultRegistry() *provider.Registry {
	reg := provider.NewRegistry()
	reg.Register(agy.New())
	reg.Register(claude.New())
	reg.Register(codex.New())
	reg.Register(pi.New())
	return reg
}

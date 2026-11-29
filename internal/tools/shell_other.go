//go:build !unix

package tools

// ShellTools returns nothing: the shell tool needs sh and process groups.
func (f *Files) ShellTools(string) []Tool { return nil }

// processes are the commands that are running; there are none without the shell tool.
type processes struct{}

func (*processes) killAll() {}

Replace text in a file: one change per call. Use this instead of a shell command such as sed to change a file.

new_text takes the place of all of old_text: a line of old_text that is to stay must be in new_text too, or it is deleted. old_text must match exactly one place, so include enough surrounding lines to make it unique. Use replace_all only when the user wants every occurrence changed; when it is unclear which occurrence they mean, ask them. Copy old_text from the file with its indentation, without the line number prefix that read_file adds. When there is no exact match, whole lines are compared again, ignoring trailing white space and the difference between typographic and plain quotes, dashes and spaces. Nothing is changed when the edit cannot be made.

The user approves each call after seeing the difference it makes. Only files inside the working directory and the system temporary directory can be changed, and not through a symbolic link.

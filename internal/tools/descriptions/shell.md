Run a command with sh -c and return its output. Use it to list and search files, run tests and builds, use git and run other programs. Do not use it to read, write or edit a file: use read_file, write_file and edit_file.

To run it in another directory give cwd; never start a command with "cd dir &&". Each call is a new process, so a cd does not last. Stdin is closed and there is no terminal, so a command that asks a question does not work. The command and its child processes are stopped after timeout_s, so do not start a server, a watcher or anything else that does not end by itself. A first configure or a build that fetches dependencies can take minutes: raise timeout_s for it.

A command that fails starts with its exit status, and stderr is labelled when there is any. Of output over about 15,000 characters the start and the end are returned, and the whole of it is saved to a file that the last line names. When you list or search, leave out build and dependency directories (for example with rg --files, or find with -prune).

Do not run destructive commands unless the user asked. The user approves each command. The directory it starts in must be inside the working directory or the system temporary directory; what the command touches is not restricted.

Create a file, or replace the whole content of an existing one. Missing parent directories are created. To change part of a file use edit_file; use this instead of a shell command such as cat or tee with a redirect.

To replace an existing file you must have read it with read_file in this session, and it must not have changed since. The user approves each call after seeing the difference it makes.

Only files inside the working directory and the system temporary directory can be written, and not through a symbolic link.

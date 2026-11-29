Read a text file. Each line of the result starts with its line number, a bar and a space, such as "12| ". That prefix is not part of the file: leave it out of anything you copy from the result. Use this instead of a shell command such as cat, head or sed to read a file.

A result holds at most about 16,000 characters; when more lines follow, its last line names the offset to continue from. Use offset and limit for a range of lines. A line over 10,000 characters is cut.

Not for directories or binary files. Only files inside the working directory and the system temporary directory can be read.

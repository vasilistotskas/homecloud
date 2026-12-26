package tool

// FFmpegFile returns the ffmpeg or ffprobe arguments that open path as an
// input: as a local file only. ffmpeg otherwise accepts any URL it has a
// protocol for, and a full build has many (http, tcp, ftp, concat, subfile):
// a path is taken as one, and a crafted file (a playlist) can name others.
// The whitelist holds for everything the input opens.
//
// strict makes ffmpeg read a video by the index the format names. Otherwise
// it takes a leftover one (hoov, which iOS 27 writes before the real moov in
// a Live Photo's video) and finds nothing in it.
func FFmpegFile(path string) []string {
	return []string{"-strict", "strict", "-protocol_whitelist", "file", "-i", "file:" + path}
}

// FFmpegStdin returns the arguments that read one input of format from
// standard input, and nothing else.
func FFmpegStdin(format string) []string {
	return []string{"-protocol_whitelist", "pipe", "-f", format, "-i", "pipe:0"}
}

package main

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var le = binary.LittleEndian
var errTruncatedWAV = errors.New("truncated_wav")

const maxPCM = 0xffffffff - 37

func header(n int64) []byte {
	b := make([]byte, 44)
	copy(b, "RIFF")
	le.PutUint32(b[4:], uint32(n+36))
	copy(b[8:], "WAVEfmt ")
	le.PutUint32(b[16:], 16)
	le.PutUint16(b[20:], 1)
	le.PutUint16(b[22:], 1)
	le.PutUint32(b[24:], 16000)
	le.PutUint32(b[28:], 32000)
	le.PutUint16(b[32:], 2)
	le.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	le.PutUint32(b[40:], uint32(n))
	return b
}

// A pending WAV is its own recovery marker. Committed audio can keep the same
// immutable path, eliminating the crash window between rename and DB commit.
type spool struct {
	dir      *os.Root
	file     *os.File
	path, id string
	bytes    int64
}

func newSpool(root, id string) (*spool, error) {
	name := id + ".wav"
	if !ownedWAV.MatchString(name) {
		return nil, errors.New("invalid_recording_id")
	}
	dir, e := openAudioDirectory(root, true)
	if e != nil {
		return nil, e
	}
	f, e := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		dir.Close()
		return nil, e
	}
	p := &spool{dir: dir, file: f, path: filepath.Join(root, "audio", name), id: id}
	if _, e = f.Write(header(0)); e != nil {
		return nil, errors.Join(e, p.discard())
	}
	return p, nil
}
func (p *spool) append(b []byte) error {
	if len(b) == 0 || len(b)%2 != 0 || len(b) > 6400 || p.bytes+int64(len(b)) > maxPCM {
		return errors.New("invalid_pcm")
	}
	n, e := p.file.Write(b)
	p.bytes += int64(n)
	return e
}
func (p *spool) seal() error {
	if p.bytes%2 != 0 { // A partial failed write can leave half of a PCM16 sample.
		size := p.bytes - 1
		if e := p.file.Truncate(44 + size); e != nil {
			return e
		}
		p.bytes = size
	}
	if _, e := p.file.WriteAt(header(p.bytes), 0); e != nil {
		return e
	}
	return p.file.Sync()
}

// The descriptor remains valid if a removable directory moves. Confirm the
// path intended for history still names that same recording before committing.
func (p *spool) verifyLocation(profile string) error {
	dir, err := openAudioDirectory(profile, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	named, err := dir.Lstat(p.id + ".wav")
	if err != nil {
		return err
	}
	opened, err := p.file.Stat()
	if err != nil {
		return err
	}
	if !named.Mode().IsRegular() || !os.SameFile(named, opened) || named.Size() != 44+p.bytes {
		return errors.New("recording_changed")
	}
	return nil
}

func (p *spool) close() error {
	var err error
	if p.file != nil {
		err = p.file.Close()
		p.file = nil
	}
	if p.dir != nil {
		err = errors.Join(err, p.dir.Close())
		p.dir = nil
	}
	return err
}
func (p *spool) discard() error {
	if p.file == nil {
		return nil
	}
	info, e := p.file.Stat()
	e = errors.Join(e, p.file.Close())
	p.file = nil
	if e == nil {
		e = removeOwnedAudio(p.dir, p.id+".wav", info)
	}
	return errors.Join(e, p.close())
}

var ownedWAV = regexp.MustCompile(`^[0-9a-f]{32}\.wav$`)

func (s *store) recover() error { return s.recoverWithRetention(nil) }

func (s *store) recoverWithRetention(policy *retentionRun) error {
	root, e := openAudioDirectory(s.root, false)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	defer root.Close()
	dir := filepath.Join(s.root, "audio")
	folder, e := root.Open(".")
	if e != nil {
		return e
	}
	defer folder.Close()
	for {
		entries, readErr := folder.ReadDir(128)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		for _, entry := range entries {
			if e = s.recoverRecording(root, dir, entry, policy); e != nil {
				return e
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
	}
}

func (s *store) recoverRecording(root *os.Root, dir string, entry os.DirEntry, policy *retentionRun) error {
	if !entry.Type().IsRegular() || !ownedWAV.MatchString(entry.Name()) {
		return nil
	}
	info, e := root.Lstat(entry.Name())
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	path := filepath.Join(dir, entry.Name())
	id := strings.TrimSuffix(entry.Name(), ".wav")
	var saved sql.NullString
	e = s.QueryRow("SELECT t.audio_path FROM recording_commits c LEFT JOIN transcriptions t ON t.id=c.transcription_id WHERE c.job_id=?", id).Scan(&saved)
	if e == nil {
		if !saved.Valid {
			if e = removeOwnedAudio(root, entry.Name(), info); e != nil && !errors.Is(e, os.ErrNotExist) {
				return e
			}
		} else {
			policy.expire(root, entry.Name(), info, saved.String, s.root)
		}
		return nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	var cancelled int
	if e = s.QueryRow("SELECT EXISTS(SELECT 1 FROM recording_discards WHERE job_id=?)", id).Scan(&cancelled); e != nil {
		return e
	}
	if cancelled != 0 {
		if e = removeOwnedAudio(root, entry.Name(), info); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		return nil
	}
	size := (info.Size() - 44) / 2 * 2
	if size < 48000 {
		if e = removeOwnedAudio(root, entry.Name(), info); e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		return nil
	}
	if size > maxPCM {
		return errors.New("audio_too_long")
	}
	f, e := root.OpenFile(entry.Name(), os.O_RDWR, 0)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	actual, e := f.Stat()
	if e != nil || !os.SameFile(info, actual) || !canRepairAudio(actual) {
		f.Close()
		if e != nil {
			return e
		}
		return errors.New("unsafe_recording_repair")
	}
	p := spool{file: f, path: path, id: id, bytes: size}
	e = f.Truncate(44 + size)
	if e == nil {
		e = p.seal()
	}
	closeErr := f.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	if _, e = s.commit(context.Background(), id, "", "（上次中斷的錄音・尚未轉錄）", path, size); e != nil {
		return e
	}
	return nil
}

// Stream PCM from RIFF, skipping optional metadata without materializing the file.
// A selected WAV can shrink while it is queued or streaming. EOF is a
// successful stop only after all bytes declared by the data chunk arrived.
type wavPayload struct{ io.LimitedReader }

func (p *wavPayload) Read(b []byte) (int, error) {
	if p.N == 0 {
		return 0, io.EOF
	}
	n, err := io.ReadFull(&p.LimitedReader, b[:min(int64(len(b)), p.N)])
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		// A regular file may return a short read with nil error before EOF.
		// Preserve complete PCM16 frames from that last read for recovery.
		if n > 0 && p.N%2 != 0 {
			n--
		}
		return n, errTruncatedWAV
	}
	return n, err
}

func wavPCM(f *os.File) (io.Reader, error) {
	r, err := nativeWAV(f)
	if err != nil {
		return nil, err
	}
	if r.rate != 16000 || r.channels != 1 {
		return nil, errors.New("requires_16k_mono_pcm16")
	}
	return r.Reader, nil
}

type waveStream struct {
	io.Reader
	rate, channels int
}

func nativeWAV(f *os.File) (*waveStream, error) {
	var h [12]byte
	if _, e := io.ReadFull(f, h[:]); e != nil || string(h[:4]) != "RIFF" || string(h[8:]) != "WAVE" {
		return nil, errors.New("invalid_wav")
	}
	info, e := f.Stat()
	if e != nil {
		return nil, e
	}
	end := int64(le.Uint32(h[4:])) + 8
	if end > info.Size() {
		return nil, errTruncatedWAV
	}
	var rate, channels int
	ok := false
	for pos := int64(12); pos+8 <= end; {
		var ch [8]byte
		if _, e := io.ReadFull(f, ch[:]); e != nil {
			return nil, e
		}
		n := int64(le.Uint32(ch[4:]))
		pos += 8
		if pos+n > end {
			return nil, errTruncatedWAV
		}
		switch string(ch[:4]) {
		case "fmt ":
			var fmt [16]byte
			if n < 16 {
				return nil, errors.New("invalid_wav")
			}
			if _, e = io.ReadFull(f, fmt[:]); e != nil {
				return nil, e
			}
			rate, channels = int(le.Uint32(fmt[4:])), int(le.Uint16(fmt[2:]))
			ok = le.Uint16(fmt[:]) == 1 && le.Uint16(fmt[14:]) == 16 && rate >= 8000 && rate <= 96000 && (channels == 1 || channels == 2)
		case "data":
			if !ok || n%int64(2*channels) != 0 {
				return nil, errors.New("requires_16k_mono_pcm16")
			}
			return &waveStream{&wavPayload{io.LimitedReader{R: f, N: n}}, rate, channels}, nil
		}
		pos += n + n%2
		if _, e = f.Seek(pos, 0); e != nil {
			return nil, e
		}
	}
	return nil, errors.New("missing_pcm")
}

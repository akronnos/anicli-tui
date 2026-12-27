package transfer

import (
	"bufio"
	"encoding/binary"
	"io"
	"math"
	"math/bits"

	"anicli-tui/internal/i18n"
)

// ffmpeg cannot keep the tracks of several inputs together: it reads on in
// the input whose track is the furthest behind, and a subtitle track that is
// silent for minutes (signs) counts as behind all along. The other inputs
// wait meanwhile, and what they hold lands hundreds of MB after the video it
// belongs to, where a player finds it too late to show. So each input gets an
// ffmpeg of its own, and joinMatroska puts what they write in order.

// Matroska element IDs.
const (
	mkvEBML        = 0x1A45DFA3
	mkvSegment     = 0x18538067
	mkvInfo        = 0x1549A966
	mkvScale       = 0x2AD7B1
	mkvTracks      = 0x1654AE6B
	mkvTrackEntry  = 0xAE
	mkvTrackNumber = 0xD7
	mkvAttachments = 0x1941A469
	mkvChapters    = 0x1043A770
	mkvTags        = 0x1254C367
	mkvTag         = 0x7373
	mkvTargets     = 0x63C0
	mkvTagTrackUID = 0x63C5
	mkvCluster     = 0x1F43B675
	mkvTimestamp   = 0xE7
	mkvSimpleBlock = 0xA3
	mkvBlockGroup  = 0xA0
	mkvBlock       = 0xA1
	mkvVoid        = 0xEC
	mkvCRC         = 0xBF
)

const (
	mkvUnknownSize = math.MaxUint64
	// mkvMaxElement bounds what is held in memory for one element: a frame,
	// or all the fonts of a file.
	mkvMaxElement = 1 << 30
	// A joined cluster ends at whichever comes first.
	mkvClusterBytes = 1 << 20
	mkvClusterTicks = 2000
	mkvMaxTracks    = 126 // numbers that fit in one byte
)

// mkvInput is one of the Matroska streams to join.
type mkvInput struct {
	r *bufio.Reader

	scale                                  uint64
	info, chapters                         []byte
	tracks, attachments, trackTags, others [][]byte // elements, header included
	numbers                                map[byte]byte

	base  int64 // of the cluster being read
	clock int64 // latest time read so far: B-frames come after a later frame
	ended bool

	// The block next in line.
	id   uint32
	data []byte
	at   int // where its track number and time are in data
	ts   int64
}

// joinMatroska writes to w one Matroska stream with the tracks of all
// inputs, every packet next to those that play with it. order gives the
// output's tracks, as an input and the position among that input's tracks.
// The first input gives the chapters and the file's own tags. ended is called
// when an input is over; an error from it stops the joining.
func joinMatroska(w io.Writer, inputs []io.Reader, order func(tracks []int) [][2]int, ended func(i int) error) error {
	in := make([]*mkvInput, len(inputs))
	counts := make([]int, len(inputs))
	// over handles an error reading input i. When it was cut short, whoever
	// writes it knows better why.
	over := func(i int, err error) error {
		if err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		in[i].ended = true
		if endErr := ended(i); endErr != nil || err == io.EOF {
			return endErr
		}
		return err
	}
	next := func(i int) error {
		if err := in[i].next(); err != nil {
			return over(i, err)
		}
		return nil
	}
	for i, r := range inputs {
		in[i] = &mkvInput{r: bufio.NewReaderSize(r, 256<<10), clock: math.MinInt64, numbers: map[byte]byte{}}
		if err := in[i].readHeader(); err != nil {
			return over(i, err)
		}
		if in[i].scale != in[0].scale {
			return i18n.Errorf("different clocks in the Matroska (%d and %d)", in[0].scale, in[i].scale)
		}
		counts[i] = len(in[i].tracks)
	}

	out := bufio.NewWriterSize(w, 256<<10)
	if err := writeJoinedHeader(out, in, order(counts)); err != nil {
		return err
	}
	for i := range in {
		if err := next(i); err != nil {
			return err
		}
	}
	var cluster []byte
	var start int64
	flush := func() error {
		if len(cluster) == 0 {
			return nil
		}
		_, err := out.Write(mkvElementHeader(mkvCluster, len(cluster)))
		if err == nil {
			_, err = out.Write(cluster)
		}
		cluster = cluster[:0]
		return err
	}
	for {
		first := -1
		for i, m := range in {
			if !m.ended && (first < 0 || m.clock < in[first].clock) {
				first = i
			}
		}
		if first < 0 {
			break
		}
		m := in[first]
		if rel := m.ts - start; len(cluster) >= mkvClusterBytes || rel > mkvClusterTicks || rel < math.MinInt16 {
			if err := flush(); err != nil {
				return err
			}
		}
		if len(cluster) == 0 {
			start = max(0, m.ts)
			cluster = append(cluster, mkvTimestamp, 0x88)
			cluster = binary.BigEndian.AppendUint64(cluster, uint64(start))
		}
		rel := m.ts - start
		number, ok := m.numbers[m.data[m.at]&0x7f]
		if !ok || rel < math.MinInt16 {
			return i18n.Errorf("unexpected Matroska block (track %d, %d ms)", m.data[m.at]&0x7f, m.ts)
		}
		m.data[m.at] = 0x80 | number
		binary.BigEndian.PutUint16(m.data[m.at+1:], uint16(int16(rel)))
		cluster = append(cluster, mkvElementHeader(m.id, len(m.data))...)
		cluster = append(cluster, m.data...)
		if err := next(first); err != nil {
			return err
		}
	}
	if err := flush(); err != nil {
		return err
	}
	return out.Flush()
}

func writeJoinedHeader(out *bufio.Writer, in []*mkvInput, order [][2]int) error {
	if len(order) > mkvMaxTracks {
		return i18n.Errorf("too many tracks to merge (%d; at most %d)", len(order), mkvMaxTracks)
	}
	var tracks, attachments, tags []byte
	for n, t := range order {
		if t[1] < 0 || t[1] >= len(in[t[0]].tracks) {
			return i18n.Error("one of the wanted tracks didn't come from the source")
		}
		entry := in[t[0]].tracks[t[1]]
		if err := in[t[0]].renumber(entry, byte(n+1)); err != nil {
			return err
		}
		tracks = append(tracks, entry...)
	}
	for i, m := range in {
		if i == 0 {
			for _, e := range m.others {
				tags = append(tags, e...)
			}
		}
		for _, e := range m.trackTags {
			tags = append(tags, e...)
		}
		for _, e := range m.attachments {
			attachments = append(attachments, e...)
		}
	}
	// EBMLVersion 1, ReadVersion 1, MaxIDLength 4, MaxSizeLength 8, DocType
	// "matroska", DocTypeVersion 4, DocTypeReadVersion 2.
	head := []byte("\x42\x86\x81\x01\x42\xf7\x81\x01\x42\xf2\x81\x04\x42\xf3\x81\x08\x42\x82\x88matroska\x42\x87\x81\x04\x42\x85\x81\x02")
	_, _ = out.Write(mkvElementHeader(mkvEBML, len(head)))
	_, _ = out.Write(head)
	_, _ = out.Write([]byte{0x18, 0x53, 0x80, 0x67, 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) // Segment, size unknown
	for _, e := range []struct {
		id   uint32
		data []byte
	}{{mkvInfo, in[0].info}, {mkvTracks, tracks}, {mkvChapters, in[0].chapters}, {mkvAttachments, attachments}, {mkvTags, tags}} {
		if len(e.data) > 0 {
			_, _ = out.Write(mkvElementHeader(e.id, len(e.data)))
			_, _ = out.Write(e.data)
		}
	}
	return out.Flush() // reports the errors of the writes before it
}

// readHeader reads up to the first cluster.
func (m *mkvInput) readHeader() error {
	m.scale = 1_000_000
	for {
		id, size, err := readMKVElement(m.r)
		if err == io.EOF && m.tracks != nil {
			return nil // tracks without a single packet
		}
		if err != nil {
			return cutShort(err)
		}
		switch id {
		case mkvSegment:
			continue
		case mkvCluster:
			if m.tracks == nil {
				return i18n.Error("Matroska without tracks")
			}
			return nil
		case mkvInfo, mkvTracks, mkvAttachments, mkvChapters, mkvTags:
		default:
			if err := m.skip(size); err != nil {
				return err
			}
			continue
		}
		data, err := m.read(nil, size)
		if err != nil {
			return err
		}
		var elements [][]byte
		err = eachMKVChild(data, func(id uint32, el, body []byte) error {
			switch id {
			case mkvCRC, mkvVoid: // of a parent that changes
				return nil
			case mkvScale:
				m.scale = mkvUint(body)
			}
			elements = append(elements, el)
			return nil
		})
		if err != nil {
			return err
		}
		switch id {
		case mkvInfo:
			m.info = data
		case mkvChapters:
			m.chapters = data
		case mkvTracks:
			m.tracks = append(m.tracks, elements...)
		case mkvAttachments:
			m.attachments = append(m.attachments, elements...)
		case mkvTags:
			for _, el := range elements {
				if mkvTagOfTrack(el) {
					m.trackTags = append(m.trackTags, el)
				} else {
					m.others = append(m.others, el)
				}
			}
		}
	}
}

// renumber gives a TrackEntry the number n, in place.
func (m *mkvInput) renumber(entry []byte, n byte) error {
	done := false
	_ = eachMKVChild(entry, func(id uint32, _, body []byte) error {
		if id != mkvTrackEntry {
			return nil
		}
		return eachMKVChild(body, func(id uint32, _, body []byte) error {
			if old := mkvUint(body); id == mkvTrackNumber && len(body) > 0 && old > 0 && old <= mkvMaxTracks {
				m.numbers[byte(old)] = n
				clear(body)
				body[len(body)-1] = n
				done = true
			}
			return nil
		})
	})
	if !done {
		return i18n.Error("Matroska track without a number")
	}
	return nil
}

// mkvTagOfTrack reports whether a Tag element is about a track, and not about
// the whole file.
func mkvTagOfTrack(el []byte) bool {
	found := false
	_ = eachMKVChild(el, func(_ uint32, _, tag []byte) error {
		return eachMKVChild(tag, func(id uint32, _, body []byte) error {
			if id != mkvTargets {
				return nil
			}
			return eachMKVChild(body, func(id uint32, _, body []byte) error {
				found = found || id == mkvTagTrackUID && mkvUint(body) != 0
				return nil
			})
		})
	})
	return found
}

// next reads the next block, or returns io.EOF after the last.
func (m *mkvInput) next() error {
	for {
		id, size, err := readMKVElement(m.r)
		if err != nil {
			return err
		}
		switch id {
		case mkvSegment, mkvCluster:
			continue
		case mkvTimestamp, mkvSimpleBlock, mkvBlockGroup:
		default:
			if err := m.skip(size); err != nil {
				return err
			}
			continue
		}
		if m.data, err = m.read(m.data, size); err != nil {
			return err
		}
		if id == mkvTimestamp {
			m.base = int64(mkvUint(m.data))
			continue
		}
		m.id, m.at = id, 0
		if id == mkvBlockGroup {
			m.at = -1
			err := eachMKVChild(m.data, func(id uint32, _, body []byte) error {
				if id == mkvBlock {
					m.at = cap(m.data) - cap(body) // body is a slice of m.data
				}
				return nil
			})
			if err != nil {
				return err
			}
			if m.at < 0 {
				continue
			}
		}
		if len(m.data) < m.at+4 || m.data[m.at]&0x80 == 0 {
			return i18n.Error("invalid Matroska block")
		}
		m.ts = m.base + int64(int16(binary.BigEndian.Uint16(m.data[m.at+1:])))
		m.clock = max(m.clock, m.ts)
		return nil
	}
}

func (m *mkvInput) skip(size uint64) error {
	if size == mkvUnknownSize {
		return i18n.Error("Matroska element without a size")
	}
	_, err := io.CopyN(io.Discard, m.r, int64(size))
	return cutShort(err)
}

// read reads size bytes, into buf when it is large enough.
func (m *mkvInput) read(buf []byte, size uint64) ([]byte, error) {
	if size > mkvMaxElement {
		return nil, i18n.Errorf("Matroska element too large (%d bytes)", size)
	}
	if uint64(cap(buf)) < size {
		buf = make([]byte, size+size/4)
	}
	buf = buf[:size]
	_, err := io.ReadFull(m.r, buf)
	return buf, cutShort(err)
}

func cutShort(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// readMKVElement reads an element's ID and size. It returns io.EOF only
// between elements.
func readMKVElement(r io.ByteReader) (id uint32, size uint64, err error) {
	b, err := r.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	n := bits.LeadingZeros8(b)
	if n > 3 {
		return 0, 0, i18n.Error("invalid Matroska")
	}
	id = uint32(b)
	for range n {
		if b, err = r.ReadByte(); err != nil {
			return 0, 0, cutShort(err)
		}
		id = id<<8 | uint32(b)
	}
	if b, err = r.ReadByte(); err != nil {
		return 0, 0, cutShort(err)
	}
	if n = bits.LeadingZeros8(b); n > 7 {
		return 0, 0, i18n.Error("invalid Matroska")
	}
	size = uint64(b) &^ (0x80 >> n)
	for range n {
		if b, err = r.ReadByte(); err != nil {
			return 0, 0, cutShort(err)
		}
		size = size<<8 | uint64(b)
	}
	if size == 1<<(7*(n+1))-1 {
		size = mkvUnknownSize
	}
	return id, size, nil
}

// eachMKVChild calls f with the elements in data: the whole element and its
// body, both within data.
func eachMKVChild(data []byte, f func(id uint32, el, body []byte) error) error {
	for off := 0; off < len(data); {
		r := byteCursor{data: data, off: off}
		id, size, err := readMKVElement(&r)
		if err != nil {
			return cutShort(err)
		}
		if size > uint64(len(data)-r.off) {
			return i18n.Error("Matroska element larger than the one it is in")
		}
		end := r.off + int(size)
		if err := f(id, data[off:end], data[r.off:end]); err != nil {
			return err
		}
		off = end
	}
	return nil
}

type byteCursor struct {
	data []byte
	off  int
}

func (c *byteCursor) ReadByte() (byte, error) {
	if c.off >= len(c.data) {
		return 0, io.EOF
	}
	c.off++
	return c.data[c.off-1], nil
}

func mkvUint(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}

// mkvElementHeader returns an element's ID and size.
func mkvElementHeader(id uint32, size int) []byte {
	var b [12]byte
	binary.BigEndian.PutUint32(b[:], id)
	binary.BigEndian.PutUint64(b[4:], uint64(size)|1<<56)
	return b[bits.LeadingZeros32(id)/8:]
}

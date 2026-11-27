package qrcode

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
)

var (
	// ErrEmptyInput indicates empty QR content.
	ErrEmptyInput = errors.New("qrcode: empty content")
	// ErrInputTooLong indicates content exceeds Version 10 EC-M byte capacity (213 bytes).
	ErrInputTooLong = errors.New("qrcode: content exceeds maximum supported length (213 bytes)")
)

// Matrix holds a square monochrome QR symbol grid (true = dark module).
type Matrix struct {
	Version int
	Size    int
	modules []bool
}

// At reports whether module (x, y) is dark.
func (m *Matrix) At(x, y int) bool {
	if m == nil || x < 0 || y < 0 || x >= m.Size || y >= m.Size {
		return false
	}
	return m.modules[y*m.Size+x]
}

type versionSpecM struct {
	dataCapBytes int
	totalBytes   int
	ecPerBlock   int
	g1Blocks     int
	g1DataBytes  int
	g2Blocks     int
	g2DataBytes  int
	alignCenters []int
}

// ISO/IEC 18004 Versions 1..10 at Error Correction Level M (EC indicator = 00).
var versionsM = [11]versionSpecM{
	{}, // 0 unused
	{dataCapBytes: 14, totalBytes: 26, ecPerBlock: 10, g1Blocks: 1, g1DataBytes: 16},
	{dataCapBytes: 26, totalBytes: 44, ecPerBlock: 16, g1Blocks: 1, g1DataBytes: 28, alignCenters: []int{6, 18}},
	{dataCapBytes: 42, totalBytes: 70, ecPerBlock: 26, g1Blocks: 1, g1DataBytes: 44, alignCenters: []int{6, 22}},
	{dataCapBytes: 62, totalBytes: 100, ecPerBlock: 18, g1Blocks: 2, g1DataBytes: 32, alignCenters: []int{6, 26}},
	{dataCapBytes: 84, totalBytes: 134, ecPerBlock: 24, g1Blocks: 2, g1DataBytes: 43, alignCenters: []int{6, 30}},
	{dataCapBytes: 106, totalBytes: 172, ecPerBlock: 16, g1Blocks: 4, g1DataBytes: 27, alignCenters: []int{6, 34}},
	{dataCapBytes: 122, totalBytes: 196, ecPerBlock: 18, g1Blocks: 4, g1DataBytes: 31, alignCenters: []int{6, 22, 38}},
	{dataCapBytes: 152, totalBytes: 242, ecPerBlock: 22, g1Blocks: 2, g1DataBytes: 38, g2Blocks: 2, g2DataBytes: 39, alignCenters: []int{6, 24, 42}},
	{dataCapBytes: 180, totalBytes: 292, ecPerBlock: 22, g1Blocks: 3, g1DataBytes: 36, g2Blocks: 2, g2DataBytes: 37, alignCenters: []int{6, 26, 46}},
	{dataCapBytes: 213, totalBytes: 346, ecPerBlock: 26, g1Blocks: 4, g1DataBytes: 43, g2Blocks: 1, g2DataBytes: 44, alignCenters: []int{6, 28, 50}},
}

var (
	gfExp [512]byte
	gfLog [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfExp[i+255] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func rsGeneratorPoly(degree int) []byte {
	poly := []byte{1}
	for i := 0; i < degree; i++ {
		next := make([]byte, len(poly)+1)
		factor := gfExp[i]
		for j, p := range poly {
			next[j] ^= p
			next[j+1] ^= gfMul(p, factor)
		}
		poly = next
	}
	return poly
}

func rsEncode(data []byte, ecCount int) []byte {
	gen := rsGeneratorPoly(ecCount)
	rem := make([]byte, len(data)+ecCount)
	copy(rem, data)
	for i := 0; i < len(data); i++ {
		coef := rem[i]
		if coef == 0 {
			continue
		}
		for j := 0; j < len(gen); j++ {
			rem[i+j] ^= gfMul(gen[j], coef)
		}
	}
	return rem[len(data):]
}

// Encode encodes UTF-8/binary content into an ISO/IEC 18004 Version 1..10 Level-M QR Matrix.
func Encode(content string) (*Matrix, error) {
	if strings.TrimSpace(content) == "" && len(content) == 0 {
		return nil, ErrEmptyInput
	}
	raw := []byte(content)
	if len(raw) == 0 {
		return nil, ErrEmptyInput
	}

	ver := 0
	for v := 1; v <= 10; v++ {
		if len(raw) <= versionsM[v].dataCapBytes {
			ver = v
			break
		}
	}
	if ver == 0 {
		return nil, ErrInputTooLong
	}

	spec := versionsM[ver]
	totalDataBytes := spec.g1Blocks*spec.g1DataBytes + spec.g2Blocks*spec.g2DataBytes
	bits := make([]byte, 0, totalDataBytes*8)
	appendBits := func(val, count int) {
		for i := count - 1; i >= 0; i-- {
			bits = append(bits, byte((val>>i)&1))
		}
	}

	// Byte mode indicator = 0100.
	appendBits(0b0100, 4)
	if ver >= 10 {
		appendBits(len(raw), 16)
	} else {
		appendBits(len(raw), 8)
	}
	for _, b := range raw {
		appendBits(int(b), 8)
	}
	maxBits := totalDataBytes * 8
	if rem := maxBits - len(bits); rem > 0 {
		term := min(4, rem)
		appendBits(0, term)
	}
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}

	codewords := make([]byte, 0, totalDataBytes)
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for j := 0; j < 8; j++ {
			b = (b << 1) | bits[i+j]
		}
		codewords = append(codewords, b)
	}
	padBytes := [2]byte{0xEC, 0x11}
	for i := 0; len(codewords) < totalDataBytes; i++ {
		codewords = append(codewords, padBytes[i%2])
	}

	// Split into blocks, compute RS EC per block, then interleave data and EC codewords.
	totalBlocks := spec.g1Blocks + spec.g2Blocks
	dataBlocks := make([][]byte, 0, totalBlocks)
	ecBlocks := make([][]byte, 0, totalBlocks)
	off := 0
	for b := 0; b < spec.g1Blocks; b++ {
		blk := codewords[off : off+spec.g1DataBytes]
		off += spec.g1DataBytes
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsEncode(blk, spec.ecPerBlock))
	}
	for b := 0; b < spec.g2Blocks; b++ {
		blk := codewords[off : off+spec.g2DataBytes]
		off += spec.g2DataBytes
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsEncode(blk, spec.ecPerBlock))
	}

	stream := make([]byte, 0, spec.totalBytes)
	maxDataLen := max(spec.g1DataBytes, spec.g2DataBytes)
	for i := 0; i < maxDataLen; i++ {
		for _, blk := range dataBlocks {
			if i < len(blk) {
				stream = append(stream, blk[i])
			}
		}
	}
	for i := 0; i < spec.ecPerBlock; i++ {
		for _, ec := range ecBlocks {
			stream = append(stream, ec[i])
		}
	}

	size := ver*4 + 17
	baseModules := make([]bool, size*size)
	reserved := make([]bool, size*size)

	setFunc := func(x, y int, dark bool) {
		if x < 0 || y < 0 || x >= size || y >= size {
			return
		}
		idx := y*size + x
		baseModules[idx] = dark
		reserved[idx] = true
	}

	drawFinder := func(ox, oy int) {
		for dy := -1; dy <= 7; dy++ {
			for dx := -1; dx <= 7; dx++ {
				x, y := ox+dx, oy+dy
				if x < 0 || y < 0 || x >= size || y >= size {
					continue
				}
				dark := false
				if dx >= 0 && dx <= 6 && dy >= 0 && dy <= 6 {
					onBorder := dx == 0 || dx == 6 || dy == 0 || dy == 6
					inCenter := dx >= 2 && dx <= 4 && dy >= 2 && dy <= 4
					dark = onBorder || inCenter
				}
				setFunc(x, y, dark)
			}
		}
	}
	drawFinder(0, 0)
	drawFinder(size-7, 0)
	drawFinder(0, size-7)

	// Alignment patterns.
	for _, cy := range spec.alignCenters {
		for _, cx := range spec.alignCenters {
			if reserved[cy*size+cx] {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					dark := max(absInt(dx), absInt(dy)) == 2 || (dx == 0 && dy == 0)
					setFunc(cx+dx, cy+dy, dark)
				}
			}
		}
	}

	// Timing patterns.
	for i := 8; i < size-8; i++ {
		dark := i%2 == 0
		if !reserved[6*size+i] {
			setFunc(i, 6, dark)
		}
		if !reserved[i*size+6] {
			setFunc(6, i, dark)
		}
	}

	// Dark module + reserve format areas.
	setFunc(8, 4*ver+9, true)
	for i := 0; i < 9; i++ {
		if i != 6 {
			reserved[8*size+i] = true
			reserved[i*size+8] = true
		}
	}
	for i := 0; i < 8; i++ {
		reserved[8*size+(size-1-i)] = true
		if i < 7 {
			reserved[(size-1-i)*size+8] = true
		}
	}

	// Reserve & populate Version Info for version >= 7.
	if ver >= 7 {
		vBits := computeVersionBits(ver)
		for i := 0; i < 18; i++ {
			dark := ((vBits >> i) & 1) != 0
			row := i / 3
			col := size - 11 + (i % 3)
			setFunc(col, row, dark)
			setFunc(row, col, dark)
		}
	}

	// Place interleaved data + EC bits in standard upward/downward right-to-left zig-zag.
	bitIdx := 0
	totalStreamBits := len(stream) * 8
	upward := true
	for right := size - 1; right > 0; right -= 2 {
		if right == 6 {
			right--
		}
		for step := 0; step < size; step++ {
			y := step
			if upward {
				y = size - 1 - step
			}
			for dx := 0; dx < 2; dx++ {
				x := right - dx
				idx := y*size + x
				if reserved[idx] {
					continue
				}
				var dark bool
				if bitIdx < totalStreamBits {
					byteVal := stream[bitIdx/8]
					dark = ((byteVal >> (7 - (bitIdx % 8))) & 1) != 0
					bitIdx++
				}
				baseModules[idx] = dark
			}
		}
		upward = !upward
	}

	// Evaluate all 8 mask patterns and choose minimum penalty.
	bestMask := 0
	bestPenalty := int(^uint(0) >> 1)
	var bestGrid []bool

	for mask := 0; mask < 8; mask++ {
		grid := make([]bool, len(baseModules))
		copy(grid, baseModules)
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				idx := y*size + x
				if reserved[idx] {
					continue
				}
				if maskMatches(mask, x, y) {
					grid[idx] = !grid[idx]
				}
			}
		}
		applyFormatBits(grid, size, mask)
		p := scoreMaskPenalty(grid, size)
		if p < bestPenalty {
			bestPenalty = p
			bestMask = mask
			bestGrid = grid
		}
	}
	_ = bestMask

	return &Matrix{
		Version: ver,
		Size:    size,
		modules: bestGrid,
	}, nil
}

// EncodeImage renders content into a crisp crisp RGBA image with quiet zone modules.
func EncodeImage(content string, modulePx, quietModules int) (*image.RGBA, error) {
	mat, err := Encode(content)
	if err != nil {
		return nil, err
	}
	if modulePx <= 0 {
		modulePx = 8
	}
	if quietModules < 0 {
		quietModules = 4
	}
	totalModules := mat.Size + 2*quietModules
	dim := totalModules * modulePx
	img := image.NewRGBA(image.Rect(0, 0, dim, dim))

	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	black := color.RGBA{R: 0, G: 0, B: 0, A: 255}
	for y := 0; y < dim; y++ {
		for x := 0; x < dim; x++ {
			img.SetRGBA(x, y, white)
		}
	}
	for my := 0; my < mat.Size; my++ {
		for mx := 0; mx < mat.Size; mx++ {
			if !mat.At(mx, my) {
				continue
			}
			px0 := (mx + quietModules) * modulePx
			py0 := (my + quietModules) * modulePx
			for dy := 0; dy < modulePx; dy++ {
				for dx := 0; dx < modulePx; dx++ {
					img.SetRGBA(px0+dx, py0+dy, black)
				}
			}
		}
	}
	return img, nil
}

// EncodePNG encodes content as a square monochrome PNG targeting sizePx pixels across.
func EncodePNG(content string, sizePx int) ([]byte, error) {
	mat, err := Encode(content)
	if err != nil {
		return nil, err
	}
	if sizePx <= 0 {
		sizePx = 256
	}
	quiet := 4
	totalModules := mat.Size + 2*quiet
	modulePx := max(2, sizePx/totalModules)
	img, err := EncodeImage(content, modulePx, quiet)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func maskMatches(mask, x, y int) bool {
	switch mask {
	case 0:
		return (x+y)%2 == 0
	case 1:
		return y%2 == 0
	case 2:
		return x%3 == 0
	case 3:
		return (x+y)%3 == 0
	case 4:
		return (y/2+x/3)%2 == 0
	case 5:
		return (x*y)%2+(x*y)%3 == 0
	case 6:
		return ((x*y)%2+(x*y)%3)%2 == 0
	case 7:
		return ((x+y)%2+(x*y)%3)%2 == 0
	default:
		return false
	}
}

func applyFormatBits(grid []bool, size, mask int) {
	// EC level M = 00 -> 5-bit data = (0b00 << 3) | mask.
	data := mask & 7
	rem := data << 10
	const poly = 0x537
	for bit := 14; bit >= 10; bit-- {
		if (rem & (1 << bit)) != 0 {
			rem ^= poly << (bit - 10)
		}
	}
	format := ((data << 10) | rem) ^ 0x5412

	for i := 0; i <= 5; i++ {
		dark := ((format >> i) & 1) != 0
		grid[i*size+8] = dark
	}
	grid[7*size+8] = ((format >> 6) & 1) != 0
	grid[8*size+8] = ((format >> 7) & 1) != 0
	grid[8*size+7] = ((format >> 8) & 1) != 0
	for i := 9; i < 15; i++ {
		grid[8*size+(14-i)] = ((format >> i) & 1) != 0
	}

	for i := 0; i <= 7; i++ {
		grid[8*size+(size-1-i)] = ((format >> i) & 1) != 0
	}
	for i := 8; i < 15; i++ {
		grid[(size-15+i)*size+8] = ((format >> i) & 1) != 0
	}
}

func computeVersionBits(ver int) int {
	rem := ver << 12
	const poly = 0x1f25
	for bit := 17; bit >= 12; bit-- {
		if (rem & (1 << bit)) != 0 {
			rem ^= poly << (bit - 12)
		}
	}
	return (ver << 12) | rem
}

func scoreMaskPenalty(grid []bool, size int) int {
	penalty := 0
	// Rule 1: 5+ consecutive same-color modules in rows & cols.
	for y := 0; y < size; y++ {
		runColor := grid[y*size]
		runLen := 1
		for x := 1; x < size; x++ {
			cur := grid[y*size+x]
			if cur == runColor {
				runLen++
			} else {
				if runLen >= 5 {
					penalty += 3 + (runLen - 5)
				}
				runColor = cur
				runLen = 1
			}
		}
		if runLen >= 5 {
			penalty += 3 + (runLen - 5)
		}
	}
	for x := 0; x < size; x++ {
		runColor := grid[x]
		runLen := 1
		for y := 1; y < size; y++ {
			cur := grid[y*size+x]
			if cur == runColor {
				runLen++
			} else {
				if runLen >= 5 {
					penalty += 3 + (runLen - 5)
				}
				runColor = cur
				runLen = 1
			}
		}
		if runLen >= 5 {
			penalty += 3 + (runLen - 5)
		}
	}
	// Rule 2: 2x2 same-color blocks.
	for y := 0; y < size-1; y++ {
		for x := 0; x < size-1; x++ {
			c := grid[y*size+x]
			if grid[y*size+x+1] == c && grid[(y+1)*size+x] == c && grid[(y+1)*size+x+1] == c {
				penalty += 3
			}
		}
	}
	// Rule 4: dark ratio balance.
	darkCount := 0
	for _, v := range grid {
		if v {
			darkCount++
		}
	}
	pct := (darkCount * 100) / len(grid)
	prev5 := (pct / 5) * 5
	next5 := prev5 + 5
	d1 := absInt(prev5-50) / 5
	d2 := absInt(next5-50) / 5
	penalty += min(d1, d2) * 10
	return penalty
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

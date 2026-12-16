package installer

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// BTNodeDescriptor is the 14-byte prefix of every HFS+ B-tree node and
// BTHeaderRec is the first record of a header node, starting at offset 14.
// Layout below is transcribed from Apple's HFSPlusFormat.h
// (apple-oss-distributions/hfs, core/hfs_format.h; also TN1150):
//
//	struct BTNodeDescriptor { // packed, 14 bytes
//	    u32 fLink; u32 bLink; u8 kind; u8 height; u16 numRecords; u16 reserved;
//	};
//	struct BTHeaderRec { // packed, 106 bytes
//	    u16 treeDepth;       //  0
//	    u32 rootNode;        //  2
//	    u32 leafRecords;     //  6
//	    u32 firstLeafNode;   // 10
//	    u32 lastLeafNode;    // 14
//	    u16 nodeSize;        // 18  -> node[32:34]
//	    u16 maxKeyLength;    // 20  -> node[34:36]
//	    u32 totalNodes;      // 22  -> node[36:40]
//	    u32 freeNodes;       // 26  -> node[40:44]
//	    u16 reserved1;       // 30  -> node[44:46]
//	    u32 clumpSize;       // 32  -> node[46:50] (misaligned on disk)
//	    u8  btreeType;       // 36  -> node[50]
//	    u8  keyCompareType;  // 37  -> node[51]
//	    u32 attributes;      // 38  -> node[52:56]
//	    u32 reserved3[16];   // 42  -> node[56:120]
//	};
//
// Note that BTHeaderRec has no numBTreeNodes field: totalNodes lives at node
// offset 36, not 42, and nodeSize at node offset 32 (14+18), not 38.
const (
	btNodeDescriptorSize = 14
	btHeaderRecSize      = 106 // 42 + 16*4
	btHeaderNodeKind     = 1   // kBTHeaderNode
	btHeaderUserDataOff  = btNodeDescriptorSize + btHeaderRecSize
	btHeaderMapRecordOff = 248
)

type btHeaderRecSpec struct {
	treeDepth      uint16
	rootNode       uint32
	leafRecords    uint32
	firstLeafNode  uint32
	lastLeafNode   uint32
	nodeSize       uint16
	maxKeyLength   uint16
	totalNodes     uint32
	freeNodes      uint32
	reserved1      uint16
	clumpSize      uint32
	btreeType      uint8
	keyCompareType uint8
	attributes     uint32
}

func decodeBTHeaderRecSpec(t *testing.T, node []byte) btHeaderRecSpec {
	t.Helper()
	if len(node) < btNodeDescriptorSize+btHeaderRecSize {
		t.Fatalf("header node too short: %d bytes", len(node))
	}
	if kind := int8(node[8]); kind != btHeaderNodeKind {
		t.Fatalf("BTNodeDescriptor.kind = %d, want %d (kBTHeaderNode)", kind, btHeaderNodeKind)
	}
	if height := node[9]; height != 0 {
		t.Fatalf("BTNodeDescriptor.height = %d, want 0", height)
	}
	if num := binary.BigEndian.Uint16(node[10:12]); num != 3 {
		t.Fatalf("BTNodeDescriptor.numRecords = %d, want 3", num)
	}
	if reserved := binary.BigEndian.Uint16(node[12:14]); reserved != 0 {
		t.Fatalf("BTNodeDescriptor.reserved = 0x%04x, want 0", reserved)
	}

	rec := node[btNodeDescriptorSize : btNodeDescriptorSize+btHeaderRecSize]
	h := btHeaderRecSpec{
		treeDepth:      binary.BigEndian.Uint16(rec[0:2]),
		rootNode:       binary.BigEndian.Uint32(rec[2:6]),
		leafRecords:    binary.BigEndian.Uint32(rec[6:10]),
		firstLeafNode:  binary.BigEndian.Uint32(rec[10:14]),
		lastLeafNode:   binary.BigEndian.Uint32(rec[14:18]),
		nodeSize:       binary.BigEndian.Uint16(rec[18:20]),
		maxKeyLength:   binary.BigEndian.Uint16(rec[20:22]),
		totalNodes:     binary.BigEndian.Uint32(rec[22:26]),
		freeNodes:      binary.BigEndian.Uint32(rec[26:30]),
		reserved1:      binary.BigEndian.Uint16(rec[30:32]),
		clumpSize:      binary.BigEndian.Uint32(rec[32:36]),
		btreeType:      rec[36],
		keyCompareType: rec[37],
		attributes:     binary.BigEndian.Uint32(rec[38:42]),
	}
	for i, b := range rec[42:106] {
		if b != 0 {
			t.Fatalf("BTHeaderRec.reserved3 byte %d = 0x%02x, want 0", i, b)
		}
	}
	return h
}

// checkBTNodeOffsetTable verifies the reverse-ordered offset table at the end
// of a B-tree node: offset[0] sits at node[len-2:len], offset[1] at
// node[len-4:len-2], and so on.
func checkBTNodeOffsetTable(t *testing.T, node []byte, want []uint16) {
	t.Helper()
	for i, w := range want {
		pos := len(node) - 2 - 2*i
		if got := binary.BigEndian.Uint16(node[pos : pos+2]); got != w {
			t.Fatalf("offset table entry %d at [%d:%d] = %d, want %d", i, pos, pos+2, got, w)
		}
	}
}

func TestHFSHeaderNodeCatalogBTHeaderRecLayout(t *testing.T) {
	const (
		maxKey   = 516
		compare  = 0xcf // kHFSCaseFolding
		attrs    = 2 | 4
		leafRecs = 12
	)
	node := hfsHeaderNode(hfsCatalogNode, hfsCatalogNodes, maxKey, attrs, compare, leafRecs)
	if len(node) != hfsCatalogNode {
		t.Fatalf("header node length = %d, want %d", len(node), hfsCatalogNode)
	}

	// Pin every raw absolute node offset of BTHeaderRec (record start 14).
	if got := binary.BigEndian.Uint16(node[32:34]); got != hfsCatalogNode {
		t.Fatalf("node[32:34] nodeSize = %d, want %d", got, hfsCatalogNode)
	}
	if got := binary.BigEndian.Uint16(node[34:36]); got != maxKey {
		t.Fatalf("node[34:36] maxKeyLength = %d, want %d", got, maxKey)
	}
	if got := binary.BigEndian.Uint32(node[36:40]); got != hfsCatalogNodes {
		t.Fatalf("node[36:40] totalNodes = %d, want %d", got, hfsCatalogNodes)
	}
	if got := binary.BigEndian.Uint32(node[40:44]); got != hfsCatalogNodes-2 {
		t.Fatalf("node[40:44] freeNodes = %d, want %d", got, hfsCatalogNodes-2)
	}
	if got := binary.BigEndian.Uint16(node[44:46]); got != 0 {
		t.Fatalf("node[44:46] reserved1 = 0x%04x, want 0", got)
	}
	if got := binary.BigEndian.Uint32(node[46:50]); got != hfsCatalogNodes*hfsCatalogNode {
		t.Fatalf("node[46:50] clumpSize = %d, want %d", got, hfsCatalogNodes*hfsCatalogNode)
	}
	if got := node[50]; got != 0 {
		t.Fatalf("node[50] btreeType = 0x%02x, want 0 (kHFSBTreeType)", got)
	}
	if got := node[51]; got != compare {
		t.Fatalf("node[51] keyCompareType = 0x%02x, want 0x%02x", got, compare)
	}
	if got := binary.BigEndian.Uint32(node[52:56]); got != attrs {
		t.Fatalf("node[52:56] attributes = 0x%x, want 0x%x", got, attrs)
	}

	h := decodeBTHeaderRecSpec(t, node)
	want := btHeaderRecSpec{
		treeDepth:      1,
		rootNode:       1,
		leafRecords:    leafRecs,
		firstLeafNode:  1,
		lastLeafNode:   1,
		nodeSize:       hfsCatalogNode,
		maxKeyLength:   maxKey,
		totalNodes:     hfsCatalogNodes,
		freeNodes:      hfsCatalogNodes - 2,
		reserved1:      0,
		clumpSize:      hfsCatalogNodes * hfsCatalogNode,
		btreeType:      0,
		keyCompareType: compare,
		attributes:     attrs,
	}
	if h != want {
		t.Fatalf("BTHeaderRec = %+v, want %+v", h, want)
	}

	// User data record (120..248) is reserved and must stay zeroed.
	for i, b := range node[btHeaderUserDataOff:btHeaderMapRecordOff] {
		if b != 0 {
			t.Fatalf("user data record byte %d = 0x%02x, want 0", i, b)
		}
	}
	// Map record starts at 248 and marks nodes 0 (header) and 1 (leaf) used.
	if got := node[btHeaderMapRecordOff]; got != 0xc0 {
		t.Fatalf("map record byte 0 = 0x%02x, want 0xc0", got)
	}
	checkBTNodeOffsetTable(t, node, []uint16{14, 120, 248, hfsCatalogNode - 8})
}

func TestHFSHeaderNodeEmptyTreeBTHeaderRecLayout(t *testing.T) {
	cases := []struct {
		name     string
		nodeSize int
		nodes    uint32
		maxKey   uint16
		attrs    uint32
	}{
		{name: "extents", nodeSize: hfsNode, nodes: hfsExtentsNodes, maxKey: 10, attrs: 2},
		{name: "attributes", nodeSize: 2 * hfsNode, nodes: hfsAttributesNodes, maxKey: 266, attrs: 2 | 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := hfsHeaderNode(tc.nodeSize, tc.nodes, tc.maxKey, tc.attrs, 0, 0)
			if len(node) != tc.nodeSize {
				t.Fatalf("header node length = %d, want %d", len(node), tc.nodeSize)
			}
			h := decodeBTHeaderRecSpec(t, node)
			want := btHeaderRecSpec{
				nodeSize:     uint16(tc.nodeSize),
				maxKeyLength: tc.maxKey,
				totalNodes:   tc.nodes,
				freeNodes:    tc.nodes - 1,
				clumpSize:    tc.nodes * uint32(tc.nodeSize),
				attributes:   tc.attrs,
			}
			if h != want {
				t.Fatalf("BTHeaderRec = %+v, want %+v", h, want)
			}
			// Only the header node is marked used in an empty tree.
			if got := node[btHeaderMapRecordOff]; got != 0x80 {
				t.Fatalf("map record byte 0 = 0x%02x, want 0x80", got)
			}
			checkBTNodeOffsetTable(t, node, []uint16{14, 120, 248, uint16(tc.nodeSize - 8)})
		})
	}
}

// TestBuildHFSPlusDiskImageCatalogHeaderBTHeaderRec end-to-ends the writer:
// it parses the generated image's catalog B-tree header node with the
// independent BTHeaderRec decoder above and then reads a file back through the
// repo's existing FindFileInHFSPlusImage reader, which itself consumes
// nodeSize at [32:34] and totalNodes at [36:40].
func TestBuildHFSPlusDiskImageCatalogHeaderBTHeaderRec(t *testing.T) {
	const payload = "hello HFS+\n"
	img := filepath.Join(t.TempDir(), "catalog-header.img")
	err := BuildHFSPlusDiskImage(img, "REIMSTEST", []HFSFile{{
		Name: "hello.txt",
		Mode: 0o100644,
		Size: int64(len(payload)),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(payload)), nil },
	}})
	if err != nil {
		t.Fatalf("BuildHFSPlusDiskImage: %v", err)
	}

	f, err := os.Open(img)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var gpt [512]byte
	if _, err := f.ReadAt(gpt[:], 512); err != nil {
		t.Fatalf("read primary GPT header: %v", err)
	}
	if string(gpt[0:8]) != "EFI PART" {
		t.Fatalf("GPT signature = %q", string(gpt[0:8]))
	}
	entriesLBA := binary.LittleEndian.Uint64(gpt[72:80])
	var partStart int64 = -1
	entry := make([]byte, 128)
	for i := uint64(0); i < 128; i++ {
		if _, err := f.ReadAt(entry, int64(entriesLBA*512+i*128)); err != nil {
			t.Fatalf("read GPT entry %d: %v", i, err)
		}
		if bytes.Equal(entry[0:16], appleHFSPlusGUID[:]) {
			partStart = int64(binary.LittleEndian.Uint64(entry[32:40])) * 512
			break
		}
	}
	if partStart < 0 {
		t.Fatal("no HFS Plus partition in generated image")
	}

	var vh [512]byte
	if _, err := f.ReadAt(vh[:], partStart+1024); err != nil {
		t.Fatalf("read HFS+ volume header: %v", err)
	}
	blockSize := int64(binary.BigEndian.Uint32(vh[40:44]))
	catalogFirstBlock := int64(binary.BigEndian.Uint32(vh[272+16 : 272+20]))
	if blockSize <= 0 || catalogFirstBlock <= 0 {
		t.Fatalf("invalid volume header geometry: blockSize=%d catalogFirstBlock=%d", blockSize, catalogFirstBlock)
	}

	node := make([]byte, hfsCatalogNode)
	if _, err := f.ReadAt(node, partStart+catalogFirstBlock*blockSize); err != nil {
		t.Fatalf("read catalog header node: %v", err)
	}
	h := decodeBTHeaderRecSpec(t, node)
	want := btHeaderRecSpec{
		treeDepth:      1,
		rootNode:       1,
		leafRecords:    4, // root folder + root thread + hello.txt + hello.txt thread
		firstLeafNode:  1,
		lastLeafNode:   1,
		nodeSize:       hfsCatalogNode,
		maxKeyLength:   516,
		totalNodes:     hfsCatalogNodes,
		freeNodes:      hfsCatalogNodes - 2,
		clumpSize:      hfsCatalogNodes * hfsCatalogNode,
		btreeType:      0,
		keyCompareType: 0xcf,
		attributes:     2 | 4,
	}
	if h != want {
		t.Fatalf("catalog BTHeaderRec = %+v, want %+v", h, want)
	}
	if got := node[btHeaderMapRecordOff]; got != 0xc0 {
		t.Fatalf("catalog map record byte 0 = 0x%02x, want 0xc0", got)
	}
	checkBTNodeOffsetTable(t, node, []uint16{14, 120, 248, hfsCatalogNode - 8})

	off, size, err := FindFileInHFSPlusImage(f, "hello.txt")
	if err != nil {
		t.Fatalf("FindFileInHFSPlusImage(hello.txt): %v", err)
	}
	if size != int64(len(payload)) {
		t.Fatalf("hello.txt size = %d, want %d", size, len(payload))
	}
	got := make([]byte, size)
	if _, err := f.ReadAt(got, off); err != nil {
		t.Fatalf("read hello.txt: %v", err)
	}
	if string(got) != payload {
		t.Fatalf("hello.txt content = %q, want %q", string(got), payload)
	}
}

package distro

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

// Lightweight zero-dependency protobuf wire decoder for AOSP update_metadata.proto.

func decodeDeltaArchiveManifest(b []byte) (AndroidPayloadManifest, error) {
	var m AndroidPayloadManifest
	pos := 0
	for pos < len(b) {
		fieldNum, wireType, n, err := consumeTag(b[pos:])
		if err != nil {
			return m, err
		}
		pos += n
		switch fieldNum {
		case 3: // optional uint32 block_size = 3
			v, vn, err := consumeVarint(b[pos:], wireType)
			if err != nil {
				return m, err
			}
			pos += vn
			m.BlockSize = uint32(v)
		case 12: // optional uint32 minor_version = 12
			v, vn, err := consumeVarint(b[pos:], wireType)
			if err != nil {
				return m, err
			}
			pos += vn
			m.MinorVersion = uint32(v)
		case 13: // repeated PartitionUpdate partitions = 13
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return m, err
			}
			pos += vn
			part, err := decodePartitionUpdate(raw)
			if err != nil {
				return m, err
			}
			m.Partitions = append(m.Partitions, part)
		case 18: // optional string security_patch_level = 18
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return m, err
			}
			pos += vn
			m.SecurityPatchLevel = string(raw)
		default:
			sn, err := skipField(b[pos:], wireType)
			if err != nil {
				return m, err
			}
			pos += sn
		}
	}
	return m, nil
}

func decodePartitionUpdate(b []byte) (AndroidPayloadPartition, error) {
	var p AndroidPayloadPartition
	pos := 0
	for pos < len(b) {
		fieldNum, wireType, n, err := consumeTag(b[pos:])
		if err != nil {
			return p, err
		}
		pos += n
		switch fieldNum {
		case 1: // required string partition_name = 1
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return p, err
			}
			pos += vn
			p.Name = string(raw)
		case 6: // optional PartitionInfo old_partition_info = 6
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return p, err
			}
			pos += vn
			oldSize, _, err := decodePartitionInfo(raw)
			if err != nil {
				return p, err
			}
			if oldSize > 0 {
				p.RequiresSource = true
			}
		case 7: // optional PartitionInfo new_partition_info = 7
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return p, err
			}
			pos += vn
			sz, hash, err := decodePartitionInfo(raw)
			if err != nil {
				return p, err
			}
			p.Size = sz
			p.SHA256 = hash
			if len(hash) > 0 {
				p.SHA256Hex = hex.EncodeToString(hash)
			}
		case 8: // repeated InstallOperation operations = 8
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return p, err
			}
			pos += vn
			op, err := decodeInstallOperation(raw)
			if err != nil {
				return p, err
			}
			if len(op.SrcExtents) > 0 || !op.Type.isFullSupported() {
				p.RequiresSource = true
			}
			p.Operations = append(p.Operations, op)
		default:
			sn, err := skipField(b[pos:], wireType)
			if err != nil {
				return p, err
			}
			pos += sn
		}
	}
	if p.Name == "" {
		return p, errors.New("partition_name missing")
	}
	return p, nil
}

func decodePartitionInfo(b []byte) (uint64, []byte, error) {
	var size uint64
	var hash []byte
	pos := 0
	for pos < len(b) {
		fieldNum, wireType, n, err := consumeTag(b[pos:])
		if err != nil {
			return 0, nil, err
		}
		pos += n
		switch fieldNum {
		case 1: // optional uint64 size = 1
			v, vn, err := consumeVarint(b[pos:], wireType)
			if err != nil {
				return 0, nil, err
			}
			pos += vn
			size = v
		case 2: // optional bytes hash = 2
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return 0, nil, err
			}
			pos += vn
			hash = append([]byte(nil), raw...)
		default:
			sn, err := skipField(b[pos:], wireType)
			if err != nil {
				return 0, nil, err
			}
			pos += sn
		}
	}
	return size, hash, nil
}

func decodeInstallOperation(b []byte) (AndroidPayloadOperation, error) {
	var op AndroidPayloadOperation
	pos := 0
	for pos < len(b) {
		fieldNum, wireType, n, err := consumeTag(b[pos:])
		if err != nil {
			return op, err
		}
		pos += n
		switch fieldNum {
		case 1: // required Type type = 1
			v, vn, err := consumeVarint(b[pos:], wireType)
			if err != nil {
				return op, err
			}
			pos += vn
			op.Type = AndroidPayloadOpType(v)
		case 2: // optional uint64 data_offset = 2
			v, vn, err := consumeVarint(b[pos:], wireType)
			if err != nil {
				return op, err
			}
			pos += vn
			op.DataOffset = v
		case 3: // optional uint64 data_length = 3
			v, vn, err := consumeVarint(b[pos:], wireType)
			if err != nil {
				return op, err
			}
			pos += vn
			op.DataLength = v
		case 4: // repeated Extent src_extents = 4
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return op, err
			}
			pos += vn
			ext, err := decodeExtent(raw)
			if err != nil {
				return op, err
			}
			op.SrcExtents = append(op.SrcExtents, ext)
		case 6: // repeated Extent dst_extents = 6
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return op, err
			}
			pos += vn
			ext, err := decodeExtent(raw)
			if err != nil {
				return op, err
			}
			op.DstExtents = append(op.DstExtents, ext)
		case 8: // optional bytes data_sha256_hash = 8
			raw, vn, err := consumeBytes(b[pos:], wireType)
			if err != nil {
				return op, err
			}
			pos += vn
			op.DataSHA256Hash = append([]byte(nil), raw...)
		default:
			sn, err := skipField(b[pos:], wireType)
			if err != nil {
				return op, err
			}
			pos += sn
		}
	}
	return op, nil
}

func decodeExtent(b []byte) (AndroidPayloadExtent, error) {
	var ext AndroidPayloadExtent
	pos := 0
	for pos < len(b) {
		fieldNum, wireType, n, err := consumeTag(b[pos:])
		if err != nil {
			return ext, err
		}
		pos += n
		switch fieldNum {
		case 1: // optional uint64 start_block = 1
			v, vn, err := consumeVarint(b[pos:], wireType)
			if err != nil {
				return ext, err
			}
			pos += vn
			ext.StartBlock = v
		case 2: // optional uint64 num_blocks = 2
			v, vn, err := consumeVarint(b[pos:], wireType)
			if err != nil {
				return ext, err
			}
			pos += vn
			ext.NumBlocks = v
		default:
			sn, err := skipField(b[pos:], wireType)
			if err != nil {
				return ext, err
			}
			pos += sn
		}
	}
	return ext, nil
}

func consumeTag(b []byte) (fieldNum uint64, wireType uint8, n int, err error) {
	v, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, 0, 0, errors.New("malformed protobuf tag varint")
	}
	return v >> 3, uint8(v & 0x7), n, nil
}

func consumeVarint(b []byte, wireType uint8) (uint64, int, error) {
	if wireType != 0 {
		return 0, 0, fmt.Errorf("expected varint wire type 0, got %d", wireType)
	}
	v, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, 0, errors.New("malformed protobuf varint")
	}
	return v, n, nil
}

func consumeBytes(b []byte, wireType uint8) ([]byte, int, error) {
	if wireType != 2 {
		return nil, 0, fmt.Errorf("expected length-delimited wire type 2, got %d", wireType)
	}
	length, n := binary.Uvarint(b)
	if n <= 0 {
		return nil, 0, errors.New("malformed protobuf length varint")
	}
	end := uint64(n) + length
	if end > uint64(len(b)) || end < uint64(n) {
		return nil, 0, errors.New("truncated protobuf length-delimited field")
	}
	return b[n:end], int(end), nil
}

func skipField(b []byte, wireType uint8) (int, error) {
	switch wireType {
	case 0:
		_, n := binary.Uvarint(b)
		if n <= 0 {
			return 0, errors.New("malformed skipped varint")
		}
		return n, nil
	case 1:
		if len(b) < 8 {
			return 0, errors.New("truncated 64-bit field")
		}
		return 8, nil
	case 2:
		_, n, err := consumeBytes(b, 2)
		return n, err
	case 5:
		if len(b) < 4 {
			return 0, errors.New("truncated 32-bit field")
		}
		return 4, nil
	default:
		return 0, fmt.Errorf("unsupported protobuf wire type %d", wireType)
	}
}

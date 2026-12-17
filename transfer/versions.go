package transfer

import (
	"context"
	"iter"

	"github.com/pablo-botella/jas3tool/s3client"
)

// Lost is an object that was deleted in a bucket that keeps versions. It comes back when
// its marks are deleted, with [s3client.Client.DeleteVersions].
type Lost struct {
	s3client.Version // the last one there was, and the one there will be again

	// Marks are the ones of having been deleted: one, or more if it was deleted when
	// it already was.
	Marks []s3client.Version
}

// Deleted finds what was deleted in a tree and can be brought back, because the bucket
// keeps versions. After an error there is no more.
func (t Tree) Deleted(ctx context.Context) iter.Seq2[Lost, error] {
	return func(yield func(Lost, error) bool) {
		var marks []s3client.Version
		key, seen := "", false // the key whose versions are coming, and whether one that is an object has come
		for v, err := range t.Client.Versions(ctx, t.Bucket, s3client.ListOptions{Prefix: t.Prefix}) {
			if err != nil {
				yield(Lost{}, err)
				return
			}
			if v.Key != key {
				key, seen, marks = v.Key, false, nil
			}
			switch {
			case seen:
			case v.Deleted:
				marks = append(marks, v)
			default:
				seen = true
				if len(marks) > 0 && !yield(Lost{Version: v, Marks: marks}, nil) {
					return
				}
			}
		}
	}
}

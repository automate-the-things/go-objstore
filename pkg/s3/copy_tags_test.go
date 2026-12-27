// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

//go:build awss3

package s3

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// The object of selfCopyFake has no tags and no annotations.
func (f *selfCopyFake) GetObjectTagging(context.Context, *s3.GetObjectTaggingInput, ...func(*s3.Options)) (*s3.GetObjectTaggingOutput, error) {
	return &s3.GetObjectTaggingOutput{}, nil
}

func (f *selfCopyFake) ListObjectAnnotations(context.Context, *s3.ListObjectAnnotationsInput, ...func(*s3.Options)) (*s3.ListObjectAnnotationsOutput, error) {
	return &s3.ListObjectAnnotationsOutput{}, nil
}

// taggedFake is an object over the CopyObject limit with tags and annotations.
type taggedFake struct {
	*partCopyFake
	tags          []types.Tag
	tagErr        error
	annotations   []*s3.ListObjectAnnotationsOutput // one entry per page
	annotationErr error
	tokens        []string // continuation tokens received
}

func newTaggedFake() *taggedFake {
	return &taggedFake{partCopyFake: newPartCopyFake(maxCopyObjectSize + 1)}
}

func (f *taggedFake) GetObjectTagging(_ context.Context, in *s3.GetObjectTaggingInput, _ ...func(*s3.Options)) (*s3.GetObjectTaggingOutput, error) {
	if f.tagErr != nil {
		return nil, f.tagErr
	}
	if aws.ToString(in.Bucket) != "test-bucket" || aws.ToString(in.Key) != "key" {
		return nil, awsErr(codeNoSuchKey)
	}
	return &s3.GetObjectTaggingOutput{TagSet: f.tags}, nil
}

func (f *taggedFake) ListObjectAnnotations(_ context.Context, in *s3.ListObjectAnnotationsInput, _ ...func(*s3.Options)) (*s3.ListObjectAnnotationsOutput, error) {
	if f.annotationErr != nil {
		return nil, f.annotationErr
	}
	if aws.ToString(in.Bucket) != "test-bucket" || aws.ToString(in.Key) != "key" {
		return nil, awsErr(codeNoSuchKey)
	}
	f.tokens = append(f.tokens, aws.ToString(in.ContinuationToken))
	if n := len(f.tokens); n <= len(f.annotations) {
		return f.annotations[n-1], nil
	}
	return &s3.ListObjectAnnotationsOutput{}, nil
}

func (f *taggedFake) update() error {
	s := &S3{svc: f, bucket: "test-bucket"}
	return s.UpdateMetadata(context.Background(), "key", &common.Metadata{ContentType: "text/plain"})
}

// startedNothing fails the test when the object could have been replaced.
func (f *taggedFake) startedNothing(t *testing.T) {
	t.Helper()
	if f.create != nil || f.complete != nil || f.copyObjectInput != nil || len(f.parts) != 0 {
		t.Errorf("created %v, completed %v, copied %v, parts %d; want no write",
			f.create != nil, f.complete != nil, f.copyObjectInput != nil, len(f.parts))
	}
}

// A metadata update of a large object carries its tags.
func TestS3_UpdateMetadata_LargeObjectKeepsTags(t *testing.T) {
	want := map[string]string{"team name": "a&b=c+d e", "k+1": "", "ü/x": "100%"}
	f := newTaggedFake()
	for k, v := range want {
		f.tags = append(f.tags, types.Tag{Key: aws.String(k), Value: aws.String(v)})
	}
	if err := f.update(); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	if f.create == nil || f.complete == nil {
		t.Fatal("the object was not copied")
	}
	sent := aws.ToString(f.create.Tagging)
	if strings.Contains(sent, "+") {
		t.Errorf("tagging %q has a bare plus", sent)
	}
	got, err := url.ParseQuery(sent)
	if err != nil {
		t.Fatalf("tagging %q does not decode: %v", sent, err)
	}
	if len(got) != len(want) {
		t.Errorf("tags = %v, want %v", got, want)
	}
	for k, v := range want {
		if len(got[k]) != 1 || got[k][0] != v {
			t.Errorf("tag %q = %q, want %q", k, got[k], v)
		}
	}

	// Without tags the field is left out.
	f = newTaggedFake()
	if err := f.update(); err != nil {
		t.Fatalf("UpdateMetadata without tags: %v", err)
	}
	if f.create == nil || f.create.Tagging != nil {
		t.Errorf("create = %+v, want one without Tagging", f.create)
	}
}

// Tags that cannot be read would be lost, so nothing is replaced.
func TestS3_UpdateMetadata_LargeObjectTagReadFails(t *testing.T) {
	for _, code := range []string{"AccessDenied", "NotImplemented"} {
		t.Run(code, func(t *testing.T) {
			f := newTaggedFake()
			f.tagErr = awsErr(code)
			if err := f.update(); !errors.Is(err, f.tagErr) {
				t.Errorf("err = %v, want %v", err, f.tagErr)
			}
			f.startedNothing(t)
		})
	}
}

// An upload cannot carry annotations, so the update is refused.
func TestS3_UpdateMetadata_LargeObjectWithAnnotationsIsRefused(t *testing.T) {
	found := &s3.ListObjectAnnotationsOutput{Annotations: make([]types.AnnotationEntry, 1)}
	for name, pages := range map[string][]*s3.ListObjectAnnotationsOutput{
		"first page":          {found},
		"after an empty page": {{NextContinuationToken: aws.String("next")}, found},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTaggedFake()
			f.annotations = pages
			err := f.update()
			if !errors.Is(err, common.ErrNotSupported) {
				t.Fatalf("err = %v, want ErrNotSupported", err)
			}
			if !strings.Contains(err.Error(), "annotations") || !strings.Contains(err.Error(), "over 5 GiB") {
				t.Errorf("err = %q does not say why", err)
			}
			if len(f.tokens) != len(pages) || f.tokens[len(pages)-1] != aws.ToString(pages[0].NextContinuationToken) {
				t.Errorf("tokens = %q for %d pages", f.tokens, len(pages))
			}
			f.startedNothing(t)
		})
	}

	// A list that fails may hide annotations.
	t.Run("list fails", func(t *testing.T) {
		f := newTaggedFake()
		f.annotationErr = awsErr("AccessDenied")
		if err := f.update(); !errors.Is(err, f.annotationErr) {
			t.Errorf("err = %v, want %v", err, f.annotationErr)
		}
		f.startedNothing(t)
	})
}

// A store without annotations still gets the update.
func TestS3_UpdateMetadata_AnnotationsNotImplemented(t *testing.T) {
	for _, code := range []string{"NotImplemented", "MethodNotAllowed"} {
		t.Run(code, func(t *testing.T) {
			f := newTaggedFake()
			f.annotationErr = awsErr(code)
			f.tags = []types.Tag{{Key: aws.String("a"), Value: aws.String("b")}}
			if err := f.update(); err != nil {
				t.Fatalf("UpdateMetadata: %v", err)
			}
			if f.complete == nil || aws.ToString(f.create.Tagging) != "a=b" {
				t.Errorf("completed %v, create = %+v", f.complete != nil, f.create)
			}
		})
	}
}

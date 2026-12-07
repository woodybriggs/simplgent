package main

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

func workspaceDir() string {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		panic("no runtime caller info available")
	}
	workspaceDir := filepath.Join(filepath.Dir(filename), "..")
	return filepath.Clean(workspaceDir)
}

func must[T any](result T, err error) T {
	if err != nil {
		panic(err)
	}
	return result
}

func main() {

	paths := []string{}

	patchesDir := filepath.Join(workspaceDir(), "_patches") // leading _ keeps go build ./... from compiling it
	vendorDir := filepath.Join(workspaceDir(), "vendor")

	filepath.WalkDir(patchesDir, func(path string, entry fs.DirEntry, err error) error {
		if entry.IsDir() {
			return nil
		}

		paths = append(paths, must(filepath.Rel(patchesDir, path)))
		return nil
	})

	for _, path := range paths {

		vendorPath := filepath.Join(vendorDir, path)
		patchesPath := filepath.Join(patchesDir, path)

		_ = must(os.Stat(vendorPath))
		_ = must(os.Stat(patchesPath))

		os.Rename(vendorPath, vendorPath+".old")
		copyPasteFile(vendorPath, patchesPath)
	}
}

func copyPasteFile(dstPath string, srcPath string) {

	srcFile := must(os.Open(srcPath))
	defer srcFile.Close()

	dstFile := must(os.Create(dstPath))
	defer dstFile.Close()

	must(io.Copy(dstFile, srcFile))
}

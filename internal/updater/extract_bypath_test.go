package updater

import "os"

// extractTarGzBinary unpacks the tar.gz at archivePath as an install unpacks
// the one it holds open (unpackTarGz): for a test that wrote it itself.
func extractTarGzBinary(archivePath, binaryName, dst string) error {
	return unpackByPath(unpackTarGz, archivePath, binaryName, dst)
}

// extractZipBinary is extractTarGzBinary for a zip (unpackZip).
func extractZipBinary(archivePath, binaryName, dst string) error {
	return unpackByPath(unpackZip, archivePath, binaryName, dst)
}

// unpackByPath opens archivePath for unpack, and closes it again.
func unpackByPath(unpack func(archive *os.File, binaryName, dst string) error, archivePath, binaryName, dst string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	return unpack(f, binaryName, dst)
}

package backup

import (
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"
)

func TestPortable(t *testing.T) {
	long := "INSERT INTO `t` VALUES ('" + strings.Repeat("x", 200<<10) + "CREATE DEFINER=`app`@`%` VIEW');\n"
	kept := long + "INSERT INTO `t` VALUES ('/*!50013 DEFINER=`app`@`%` SQL');\n"
	in := kept + "/*!50001 CREATE ALGORITHM=UNDEFINED */\n/*!50013 DEFINER=`app`@`%` SQL SECURITY DEFINER */\n" +
		"/*!50003 CREATE*/ /*!50017 DEFINER=`app`@`%`*/ /*!50003 TRIGGER `a` */;;\nCREATE DEFINER=`app`@`%` PROCEDURE `p`()\nlast"
	want := kept + "/*!50001 CREATE ALGORITHM=UNDEFINED */\n/*!50013  SQL SECURITY DEFINER */\n" +
		"/*!50003 CREATE*/ /*!50017 */ /*!50003 TRIGGER `a` */;;\nCREATE  PROCEDURE `p`()\nlast"
	var dump bytes.Buffer
	z := gzip.NewWriter(&dump)
	io.WriteString(z, in)
	z.Close()
	whole := dump.Bytes()

	r, err := gzip.NewReader(Portable(io.NopCloser(bytes.NewReader(whole))))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || string(got) != want {
		t.Fatalf("got %q, %v", got[max(0, len(got)-300):], err)
	}
	// A dump that breaks off must not look complete.
	if _, err := io.ReadAll(Portable(io.NopCloser(bytes.NewReader(whole[:len(whole)-9])))); err == nil {
		t.Fatal("a cut off dump passed")
	}
}

# Input files are the protected and proposed versions of the same manifest.
# Every original test must remain, and every added line must name a new Go test.
!/^[T]est[A-Z0-9][A-Za-z0-9]*$/ { invalid = 1 }
FILENAME == ARGV[1] { if (old[$0]++) invalid = 1; before++; next }
{ if (current[$0]++) invalid = 1; after++ }
END {
    for (name in old) if (!(name in current)) invalid = 1
    exit (invalid || before == 0 || after <= before)
}

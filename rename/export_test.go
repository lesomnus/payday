package rename

// Walk is [walk], for a test of it alone.
var Walk = walk

// Batch makes a batch of [Members] `n` rows until the returned func is
// called: a test of more rows than one batch would otherwise write a
// thousand.
func Batch(n int) func() {
	was := batch
	batch = n
	return func() { batch = was }
}

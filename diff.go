package live

import (
	"bytes"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

const _debug = false

// LiveRendered an attribute key to show that a DOM has been rendered by live.
const LiveRendered = "live-rendered"

// liveAnchorPrefix prefixes injected anchors.
const liveAnchorPrefix = "_l"
const liveAnchorSep = -1

// PatchAction available actions to take by a patch.
type PatchAction uint32

// Actions available.
const (
	Noop PatchAction = iota
	Replace
	Append
	Prepend
	// Sync carries the whole page, for a client whose page the server does
	// not know. The client works out what has changed.
	Sync
)

// anchorGenerator generates an ID for a node in the tree.
type anchorGenerator struct {
	idx []int
}

func newAnchorGenerator() anchorGenerator {
	return anchorGenerator{idx: []int{}}
}

// inc increment the current index.
func (n anchorGenerator) inc() anchorGenerator {
	if len(n.idx) == 0 {
		return anchorGenerator{idx: []int{1}}
	}
	o := make([]int, len(n.idx))
	copy(o, n.idx)
	o[len(o)-1]++
	return anchorGenerator{idx: o}
}

// level increase the depth.
func (n anchorGenerator) level() anchorGenerator {
	o := make([]int, len(n.idx))
	copy(o, n.idx)
	o = append(o, liveAnchorSep, 0)
	return anchorGenerator{idx: o}
}

func (n anchorGenerator) String() string {
	var sb strings.Builder
	sb.WriteString(liveAnchorPrefix)
	for _, i := range n.idx {
		if i == liveAnchorSep {
			sb.WriteByte('_')
		} else {
			sb.WriteString(strconv.Itoa(i))
		}
	}
	return sb.String()
}

// Patch a location in the frontend dom.
type Patch struct {
	Anchor string
	Action PatchAction
	HTML   string
}

func (p Patch) String() string {
	action := ""
	switch p.Action {
	case Noop:
		action = "NO"
	case Replace:
		action = "RE"
	case Append:
		action = "AP"
	case Prepend:
		action = "PR"
	case Sync:
		action = "SY"
	}

	return fmt.Sprintf("%s %s %s", p.Anchor, action, p.HTML)
}

// Diff compare two node states and return patches.
func Diff(current, proposed *html.Node) ([]Patch, error) {
	patches := diffTrees(current, proposed)
	output := make([]Patch, len(patches))

	for idx, p := range patches {
		var buf bytes.Buffer
		if p.Node != nil {
			if err := html.Render(&buf, p.Node); err != nil {
				return nil, fmt.Errorf("failed to render patch: %w", err)
			}
		}

		output[idx] = Patch{
			Anchor: p.Anchor,
			//Path:   p.Path[2:],
			Action: p.Action,
			HTML:   buf.String(),
		}
	}

	return output, nil
}

// patch describes how to modify a dom.
type patch struct {
	Anchor string
	Action PatchAction
	Node   *html.Node
}

// differ handles state for recursive diffing.
type differ struct {
	// `live-update` handler.
	updateNode     *html.Node
	updateModifier PatchAction
}

// diffTrees compares two html Nodes and outputs patches.
func diffTrees(current, proposed *html.Node) []patch {
	d := &differ{}
	anchorTree(current, newAnchorGenerator())
	anchorTree(proposed, newAnchorGenerator())
	return d.compareNodes(current, proposed, "")
}

func anchorTree(root *html.Node, id anchorGenerator) {
	for node := root; node != nil; node = node.NextSibling {
		if node.FirstChild != nil {
			anchorTree(node.FirstChild, id.level())
		}
		if nodeRelevant(node) && !hasAnchor(node) {
			node.Attr = append(node.Attr, html.Attribute{Key: id.String()})
		}
		id = id.inc()
	}
}

func shapeTree(root *html.Node) {
	for node := root; node != nil; {
		next := node.NextSibling
		if node.FirstChild != nil {
			shapeTree(node.FirstChild)
		}

		// Live is rendering this DOM tree so indicate that it has done so
		// so that the client side knows to attempt to connect.
		if node.Type == html.ElementNode && node.Data == "body" {
			if !hasAttr(node, LiveRendered) {
				node.Attr = append(node.Attr, html.Attribute{Key: LiveRendered})
			}
		}

		debugNodeLog("checking", node)
		if !nodeRelevant(node) {
			if node.Parent != nil {
				debugNodeLog("removingNode", node)
				node.Parent.RemoveChild(node)
			}
		}
		node = next
	}
}

func hasAnchor(node *html.Node) bool {
	for _, a := range node.Attr {
		if strings.HasPrefix(a.Key, liveAnchorPrefix) {
			return true
		}
	}
	return false
}

func hasAttr(node *html.Node, key string) bool {
	for _, a := range node.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func (d *differ) compareNodes(oldNode, newNode *html.Node, parentAnchor string) []patch {
	debugNodeLog("compareNodes oldNode", oldNode)
	debugNodeLog("compareNodes newNode", newNode)
	patches := []patch{}

	// Same so no patch.
	if oldNode == nil && newNode == nil {
		return patches
	}

	// If oldNode is nothing we need to append the new node.
	if oldNode == nil {
		if !nodeRelevant(newNode) {
			return []patch{}
		}
		return append(
			patches,
			d.generatePatch(newNode, parentAnchor, Append),
		)
	}

	// If newNode does not exist, we need to patch a removal.
	if newNode == nil {
		if !nodeRelevant(oldNode) {
			return []patch{}
		}
		return append(patches, d.generatePatch(newNode, findAnchor(oldNode), Replace))
	}

	// Check for `live-update` modifiers. Save and restore so the modifier
	// doesn't leak into sibling subtrees.
	savedNode, savedModifier := d.updateNode, d.updateModifier
	d.liveUpdateCheck(newNode)

	// If nodes at this position are not equal patch a replacement.
	if !nodeEqual(oldNode, newNode) {
		patches = append(patches, d.generatePatch(newNode, parentAnchor, Replace))
		d.updateNode, d.updateModifier = savedNode, savedModifier
		return patches
	}

	newChildren := generateNodeList(newNode.FirstChild)
	oldChildren := generateNodeList(oldNode.FirstChild)

	if d.updateNode == nil && replaceable(newNode) && textChanged(oldChildren, newChildren) {
		d.updateNode, d.updateModifier = savedNode, savedModifier
		return append(patches, d.generatePatch(newNode, parentAnchor, Replace))
	}

	for i := 0; i < len(newChildren) || i < len(oldChildren); i++ {
		if i >= len(newChildren) {
			patches = append(patches, d.compareNodes(oldChildren[i], nil, findAnchor(oldNode))...)
		} else if i >= len(oldChildren) {
			patches = append(patches, d.compareNodes(nil, newChildren[i], findAnchor(oldNode))...)
		} else {
			patches = append(patches, d.compareNodes(oldChildren[i], newChildren[i], findAnchor(oldNode))...)
		}
	}

	d.updateNode, d.updateModifier = savedNode, savedModifier
	return patches
}

// textChanged reports if a relevant text node was added, removed, swapped with
// another type of node, or had its content changed. Text has no anchor in the
// browser, so a patch can only update it by replacing its parent.
func textChanged(oldChildren, newChildren []*html.Node) bool {
	isText := func(nodes []*html.Node, i int) bool {
		return i < len(nodes) && nodes[i].Type == html.TextNode && nodeRelevant(nodes[i])
	}
	for i := range max(len(oldChildren), len(newChildren)) {
		oldText := isText(oldChildren, i)
		newText := isText(newChildren, i)
		if oldText != newText {
			return true
		}
		if oldText && oldChildren[i].Data != newChildren[i].Data {
			return true
		}
	}
	return false
}

// replaceable reports if the client can replace a node. It can't do that with
// the document or its html, head and body.
func replaceable(node *html.Node) bool {
	if node.Type != html.ElementNode {
		return false
	}
	switch node.Data {
	case "html", "head", "body":
		return false
	}
	return true
}

func (d *differ) generatePatch(node *html.Node, target string, action PatchAction) patch {
	if node == nil {
		return patch{
			Anchor: d.patchAnchor(target),
			Action: d.patchAction(action),
			Node:   nil,
		}
	}
	debugNodeLog("generatePatch", node)
	switch {
	case node.Type == html.TextNode:
		return patch{
			Anchor: d.patchAnchor(target),
			Action: d.patchAction(action),
			Node:   node.Parent,
		}
	case action == Append:
		return patch{
			Anchor: d.patchAnchor(target),
			Action: d.patchAction(action),
			Node:   node,
		}
	default:
		return patch{
			Anchor: d.patchAnchor(findAnchor(node)),
			Action: d.patchAction(action),
			Node:   node,
		}
	}
}

func findAnchor(node *html.Node) string {
	for _, a := range node.Attr {
		if strings.HasPrefix(a.Key, liveAnchorPrefix) {
			return a.Key
		}
	}
	return ""
}

// liveUpdateCheck check for an update modifier for this node.
func (d *differ) liveUpdateCheck(node *html.Node) {
	for _, attr := range node.Attr {
		if attr.Key != "live-update" {
			continue
		}
		switch attr.Val {
		case "replace":
			d.updateNode = node
			d.updateModifier = Replace
		case "ignore":
			d.updateNode = node
			d.updateModifier = Noop
		case "append":
			d.updateNode = node
			d.updateModifier = Append
		case "prepend":
			d.updateNode = node
			d.updateModifier = Prepend
		}
		break
	}
}

// patchAction in the current state of the differ get the patch
// action.
func (d *differ) patchAction(action PatchAction) PatchAction {
	if d.updateNode != nil {
		return d.updateModifier
	}
	return action
}

// patchAnchor in the current state of the differ get the patch
// anchor.
func (d *differ) patchAnchor(path string) string {
	if d.updateNode != nil {
		return findAnchor(d.updateNode)
	}
	return path
}

// nodeRelevant check if this node is relevant.
func nodeRelevant(node *html.Node) bool {
	if node.Type == html.TextNode {
		debugNodeLog("textNode", node)
	}
	if node.Type == html.TextNode && len(strings.TrimSpace(node.Data)) == 0 {
		return false
	}
	return true
}

// nodeEqual check if one node is equal to another.
func nodeEqual(oldNode *html.Node, newNode *html.Node) bool {
	// Type and namespace check
	if oldNode.Type != newNode.Type || oldNode.Namespace != newNode.Namespace {
		return false
	}
	if len(oldNode.Attr) != len(newNode.Attr) {
		return false
	}
	// Attribute check
	for _, c := range newNode.Attr {
		found := false
		for _, l := range oldNode.Attr {
			if c == l {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	// Data check. White space counts, as it shows in a <pre>, in a <textarea>,
	// with the CSS white-space property and next to inline elements.
	return oldNode.Data == newNode.Data
}

// generateNodeList create a list of sibling nodes.
func generateNodeList(node *html.Node) []*html.Node {
	list := []*html.Node{}
	if node == nil {
		return list
	}

	current := getFirstSibling(node)
	for {
		list = append(list, current)
		if current.NextSibling == nil {
			break
		} else {
			current = current.NextSibling
		}
	}
	return list
}

// getFirstSibling takes a node and finds the "first" node in the sibling
// list.
func getFirstSibling(node *html.Node) *html.Node {
	for node.PrevSibling != nil {
		node = node.PrevSibling
	}
	return node
}

func debugNodeLog(msg string, node *html.Node) {
	if !_debug {
		return
	}

	if node == nil {
		return
	}

	var d bytes.Buffer
	html.Render(&d, node)
	slog.Debug(msg, "type", node.Type, "data", `s"`+node.Data+`"e`, "render", `s"`+d.String()+`"e`)
}

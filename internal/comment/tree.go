package comment

import "github.com/senshinya/blog-comment/internal/store"

// Assemble 把顶层评论与其全部后代拼成先序列表，并裁掉「已删除且没有未删除后代」的节点。
// 输入的顺序就是同层的输出顺序（调用方已按 created_at, id 排好）。全程用显式栈，不递归。
func Assemble(roots, descendants []store.CommentWithUser) []store.CommentWithUser {
	children := map[int64][]*store.CommentWithUser{}
	for i := range descendants {
		d := &descendants[i]
		if d.ParentID == nil {
			continue
		}
		children[*d.ParentID] = append(children[*d.ParentID], d)
	}

	type frame struct {
		n       *store.CommentWithUser
		visited bool
	}
	live := map[int64]bool{}
	out := make([]store.CommentWithUser, 0, len(roots)+len(descendants))

	for i := range roots {
		root := &roots[i]

		// 后序遍历：live[n] = n 未删除 || 任一子节点 live
		stack := []frame{{root, false}}
		for len(stack) > 0 {
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !f.visited {
				stack = append(stack, frame{f.n, true})
				for _, ch := range children[f.n.ID] {
					stack = append(stack, frame{ch, false})
				}
				continue
			}
			l := !f.n.Deleted()
			if !l {
				for _, ch := range children[f.n.ID] {
					if live[ch.ID] {
						l = true
						break
					}
				}
			}
			live[f.n.ID] = l
		}
		if !live[root.ID] {
			continue
		}

		// 先序拍平，跳过非 live 节点；子节点倒序压栈以保持输入顺序
		pre := []*store.CommentWithUser{root}
		for len(pre) > 0 {
			n := pre[len(pre)-1]
			pre = pre[:len(pre)-1]
			out = append(out, *n)
			ch := children[n.ID]
			for j := len(ch) - 1; j >= 0; j-- {
				if live[ch[j].ID] {
					pre = append(pre, ch[j])
				}
			}
		}
	}
	return out
}

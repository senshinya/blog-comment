package importer

const queryCategories = `
query Categories($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    discussionCategories(first: 25) { nodes { id name } }
  }
}`

const queryDiscussions = `
query Discussions($owner: String!, $name: String!, $category: ID!, $after: String) {
  repository(owner: $owner, name: $name) {
    discussions(first: 100, after: $after, categoryId: $category, orderBy: {field: CREATED_AT, direction: ASC}) {
      pageInfo { hasNextPage endCursor }
      nodes { id number title }
    }
  }
}`

const queryComments = userFragment + `
query Comments($id: ID!, $after: String) {
  node(id: $id) {
    ... on Discussion {
      comments(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { id body createdAt lastEditedAt author { __typename ...UserFields } }
      }
    }
  }
}`

const queryReplies = userFragment + `
query Replies($id: ID!, $after: String) {
  node(id: $id) {
    ... on DiscussionComment {
      replies(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { id body createdAt lastEditedAt author { __typename ...UserFields } }
      }
    }
  }
}`

const queryDiscussionReactions = userFragment + `
query DiscussionReactions($id: ID!, $after: String) {
  node(id: $id) {
    ... on Discussion {
      reactions(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { content createdAt user { ...UserFields } }
      }
    }
  }
}`

const queryCommentReactions = userFragment + `
query CommentReactions($id: ID!, $after: String) {
  node(id: $id) {
    ... on DiscussionComment {
      reactions(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { content createdAt user { ...UserFields } }
      }
    }
  }
}`

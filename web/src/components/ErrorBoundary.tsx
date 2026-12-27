import { Component, type ReactNode } from 'react'

// ErrorBoundary keeps the navigation usable when one page fails to draw.
// Give it a key per page, so moving to another page starts clean.
export class ErrorBoundary extends Component<{ children: ReactNode }, { error?: Error }> {
  state: { error?: Error } = {}

  static getDerivedStateFromError(error: Error) {
    return { error }
  }

  render() {
    if (!this.state.error) return this.props.children
    return (
      <div className="panel error" role="alert">
        <p>This page could not be displayed: {this.state.error.message}</p>
        <button onClick={() => this.setState({ error: undefined })}>Try again</button>
      </div>
    )
  }
}

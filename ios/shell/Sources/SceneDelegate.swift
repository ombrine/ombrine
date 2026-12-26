import UIKit

/// Manages the app's single UIWindowScene, lifecycle transitions, and incoming
/// URL contexts.
final class SceneDelegate: UIResponder, UIWindowSceneDelegate {
    var window: UIWindow?

    func scene(
        _ scene: UIScene,
        willConnectTo session: UISceneSession,
        options connectionOptions: UIScene.ConnectionOptions
    ) {
        guard let windowScene = scene as? UIWindowScene else { return }
        let shell = Shell.shared
        let vc = BrowserViewController(shell: shell)
        shell.viewController = vc

        let win = UIWindow(windowScene: windowScene)
        win.rootViewController = vc
        win.makeKeyAndVisible()
        self.window = win

        shell.startIfNeeded(scale: Double(windowScene.screen.scale))
        vc.sendCurrentConfig(force: true)

        forwardURLContexts(connectionOptions.urlContexts)
    }

    func scene(_ scene: UIScene, openURLContexts URLContexts: Set<UIOpenURLContext>) {
        forwardURLContexts(URLContexts)
    }

    func sceneWillEnterForeground(_ scene: UIScene) {
        Shell.shared.willEnterForeground()
    }

    func sceneDidBecomeActive(_ scene: UIScene) {
        Shell.shared.didBecomeActive()
    }

    func sceneWillResignActive(_ scene: UIScene) {
        Shell.shared.willResignActive()
    }

    func sceneDidEnterBackground(_ scene: UIScene) {
        Shell.shared.didEnterBackground()
    }

    private func forwardURLContexts(_ contexts: Set<UIOpenURLContext>) {
        for ctx in contexts {
            if let valid = URLFilter.validWebURL(ctx.url.absoluteString) {
                Shell.shared.sendIntent(kind: 1, text: valid)
            }
        }
    }
}

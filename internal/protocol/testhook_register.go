package protocol

import "github.com/onprs/ByebyeOCS-Chaoxing/internal/testhook"

func init() {
	testhook.NewPlatformWithHTTP = func(raw any, overrides testhook.HTTPOverrides) (any, error) {
		options := raw.(Options)
		options.allowPrivateNetworks = overrides.AllowPrivateNetworks
		options.newClient = overrides.NewClient
		return NewPlatform(options)
	}
	testhook.NewHTTPExecutorWithHTTP = func(raw any, overrides testhook.HTTPOverrides) (any, error) {
		options := raw.(HTTPExecutorOptions)
		options.allowPrivateNetworks = overrides.AllowPrivateNetworks
		options.newClient = overrides.NewClient
		return NewHTTPExecutor(options)
	}
	testhook.NewVerifierWithHTTP = func(raw any, overrides testhook.HTTPOverrides) (any, error) {
		options := raw.(VerifierOptions)
		options.allowPrivateNetworks = overrides.AllowPrivateNetworks
		options.newClient = overrides.NewClient
		return NewVerifier(options)
	}
	testhook.NewJSONProbeWithHTTP = func(raw any, overrides testhook.HTTPOverrides) (any, error) {
		options := raw.(JSONProbeOptions)
		options.allowPrivateNetworks = overrides.AllowPrivateNetworks
		options.newClient = overrides.NewClient
		return NewJSONSubjectProbe(options)
	}
	testhook.NewProfileProbeWithHTTP = func(raw any, overrides testhook.HTTPOverrides) (any, error) {
		options := raw.(ProfileProbeOptions)
		options.allowPrivateNetworks = overrides.AllowPrivateNetworks
		options.newClient = overrides.NewClient
		return NewProfileSubjectProbe(options)
	}
	testhook.EncodeSessionForTest = func(raw any) ([]byte, error) {
		return encodeSession(raw.(Session))
	}
}

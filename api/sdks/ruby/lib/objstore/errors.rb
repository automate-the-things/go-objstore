module ObjectStore
  class Error < StandardError; end
  class ConnectionError < Error; end
  class NotFoundError < Error; end
  class ValidationError < Error; end

  # Raised by add_policy for a policy that does not state its rule in full: the
  # new rule would match more objects than the listed one.
  class ProviderOnlyPolicyError < ValidationError
    def initialize(msg = "only the storage provider can apply this lifecycle policy")
      super
    end
  end

  class ServerError < Error; end
  class TimeoutError < Error; end
  class ProtocolError < Error; end
  class AuthenticationError < Error; end
  class AuthorizationError < Error; end
  class AlreadyExistsError < Error; end
  class RateLimitError < Error; end
end

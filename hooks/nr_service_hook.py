"""Names the service for every transaction without touching the application's routes.
Load it next to the agent (an import in the entry file, or sitecustomize). One wrapper on Flask's request dispatch;
the name is the agent's own entity name (the app_name from its config), read from the linking metadata."""
import newrelic.agent
from newrelic.common.object_wrapper import wrap_function_wrapper

def _wrapper(wrapped, instance, args, kwargs):
    # Empty until the agent has connected (the first requests of a process): then nothing is set, and the receiver
    # names those spans from the next tagged transaction of the run or its fallback.
    name = newrelic.agent.get_linking_metadata().get("entity.name")
    if name:
        newrelic.agent.add_custom_attribute("service", name)
    return wrapped(*args, **kwargs)

wrap_function_wrapper("flask.app", "Flask.full_dispatch_request", _wrapper)
